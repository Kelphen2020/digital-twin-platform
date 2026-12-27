// Package onvif implements the small subset of the ONVIF Device/Media services
// needed to adopt an IP camera: device information, capabilities, media
// profiles, the RTSP stream URI, plus WS-Discovery (P56.0).
//
// The client speaks SOAP 1.2 with WS-Security UsernameToken PasswordDigest,
// which is what most ONVIF Profile S cameras expect. Real devices differ in
// quirks (HTTP digest instead of WS-Security, non-standard namespaces), so the
// XML parsing is intentionally local-name based and tolerant.
package onvif

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// SOAP actions.
const (
	ActionGetDeviceInformation = "http://www.onvif.org/ver10/device/wsdl/GetDeviceInformation"
	ActionGetCapabilities      = "http://www.onvif.org/ver10/device/wsdl/GetCapabilities"
	ActionGetProfiles          = "http://www.onvif.org/ver10/media/wsdl/GetProfiles"
	ActionGetStreamURI         = "http://www.onvif.org/ver10/media/wsdl/GetStreamUri"
)

// Credentials are the camera's ONVIF account (empty for anonymous devices).
type Credentials struct {
	Username string
	Password string
}

// DeviceInfo is the subset of GetDeviceInformation the UI shows.
type DeviceInfo struct {
	Manufacturer    string `json:"manufacturer"`
	Model           string `json:"model"`
	FirmwareVersion string `json:"firmware_version"`
	SerialNumber    string `json:"serial_number"`
	HardwareID      string `json:"hardware_id"`
}

// Profile is one media profile and (when probed) its RTSP stream URI.
type Profile struct {
	Token     string `json:"token"`
	Name      string `json:"name"`
	StreamURI string `json:"stream_uri,omitempty"`
}

// ProbeResult is returned by Probe: device identity + profiles + stream URIs.
type ProbeResult struct {
	Endpoint   string     `json:"endpoint"`
	Device     DeviceInfo `json:"device"`
	MediaXAddr string     `json:"media_xaddr,omitempty"`
	Profiles   []Profile  `json:"profiles"`
	StreamURI  string     `json:"stream_uri,omitempty"`
}

// Client is a stateless ONVIF SOAP client.
type Client struct {
	HTTP *http.Client
}

// NewClient returns a client with a sane per-request timeout.
func NewClient(timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	return &Client{HTTP: &http.Client{Timeout: timeout}}
}

// Probe runs GetDeviceInformation → GetCapabilities → GetProfiles →
// GetStreamUri for every profile and returns the combined result.
func (c *Client) Probe(ctx context.Context, endpoint, username, password string) (ProbeResult, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return ProbeResult{}, errors.New("endpoint is required")
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ProbeResult{}, errors.New("endpoint must be an http(s) URL")
	}
	creds := Credentials{Username: username, Password: password}
	result := ProbeResult{Endpoint: endpoint}

	rawInfo, err := c.call(ctx, endpoint, ActionGetDeviceInformation,
		`<tds:GetDeviceInformation/>`, creds)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("GetDeviceInformation: %w", err)
	}
	result.Device = parseDeviceInfo(rawInfo)

	rawCaps, err := c.call(ctx, endpoint, ActionGetCapabilities,
		`<tds:GetCapabilities><tds:Category>All</tds:Category></tds:GetCapabilities>`, creds)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("GetCapabilities: %w", err)
	}
	result.MediaXAddr = parseMediaXAddr(rawCaps)
	if result.MediaXAddr == "" {
		// Many cameras expose media_service next to device_service; fall back to
		// that convention when the capabilities response is non-standard.
		result.MediaXAddr = deriveMediaXAddr(endpoint)
	}
	if result.MediaXAddr == "" {
		return ProbeResult{}, errors.New("GetCapabilities: no media XAddr returned")
	}

	rawProfiles, err := c.call(ctx, result.MediaXAddr, ActionGetProfiles, `<trt:GetProfiles/>`, creds)
	if err != nil {
		return ProbeResult{}, fmt.Errorf("GetProfiles: %w", err)
	}
	profiles := parseProfiles(rawProfiles)
	if len(profiles) == 0 {
		return ProbeResult{}, errors.New("GetProfiles: device returned no media profiles")
	}
	for i := range profiles {
		body := `<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream>` +
			`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup>` +
			`<trt:ProfileToken>` + xmlEscape(profiles[i].Token) + `</trt:ProfileToken></trt:GetStreamUri>`
		rawURI, uriErr := c.call(ctx, result.MediaXAddr, ActionGetStreamURI, body, creds)
		if uriErr != nil {
			// One broken profile should not hide the others.
			continue
		}
		profiles[i].StreamURI = parseStreamURI(rawURI)
		if result.StreamURI == "" && profiles[i].StreamURI != "" {
			result.StreamURI = profiles[i].StreamURI
		}
	}
	result.Profiles = profiles
	if result.StreamURI == "" {
		return result, errors.New("GetStreamUri: no profile returned an RTSP stream URI")
	}
	return result, nil
}

// call sends one SOAP request and returns the response body, converting HTTP
// errors and SOAP faults into Go errors.
func (c *Client) call(ctx context.Context, endpoint, action, body string, creds Credentials) ([]byte, error) {
	envelope := buildEnvelope(action, body, creds)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(envelope)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `application/soap+xml; charset=utf-8`)
	req.Header.Set("Accept", "application/soap+xml")
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if fault := soapFaultMessage(data); fault != "" {
		return nil, errors.New("SOAP fault: " + fault)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(data))
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("device returned HTTP %d: %s", resp.StatusCode, snippet)
	}
	return data, nil
}

// PasswordDigest computes the WS-Security UsernameToken digest:
// Base64(SHA1(nonce || created || password)).
func PasswordDigest(nonce []byte, created, password string) string {
	hash := sha1.New()
	hash.Write(nonce)
	hash.Write([]byte(created))
	hash.Write([]byte(password))
	return base64.StdEncoding.EncodeToString(hash.Sum(nil))
}

// buildEnvelope builds a SOAP 1.2 envelope with optional WS-Security header.
func buildEnvelope(action, body string, creds Credentials) string {
	var header strings.Builder
	if creds.Username != "" {
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			// Extremely unlikely; still produce a valid (deterministic) nonce.
			nonce = []byte("0123456789abcdef")
		}
		created := time.Now().UTC().Format("2006-01-02T15:04:05Z")
		digest := PasswordDigest(nonce, created, creds.Password)
		header.WriteString(`<wsse:Security xmlns:wsse="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd" xmlns:wsu="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd" s:mustUnderstand="1"><wsse:UsernameToken><wsse:Username>`)
		header.WriteString(xmlEscape(creds.Username))
		header.WriteString(`</wsse:Username><wsse:Password Type="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest">`)
		header.WriteString(digest)
		header.WriteString(`</wsse:Password><wsse:Nonce EncodingType="http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary">`)
		header.WriteString(base64.StdEncoding.EncodeToString(nonce))
		header.WriteString(`</wsse:Nonce><wsu:Created>`)
		header.WriteString(created)
		header.WriteString(`</wsu:Created></wsse:UsernameToken></wsse:Security>`)
	}
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:tds="http://www.onvif.org/ver10/device/wsdl" ` +
		`xmlns:trt="http://www.onvif.org/ver10/media/wsdl" ` +
		`xmlns:tt="http://www.onvif.org/ver10/schema">` +
		`<s:Header>` + header.String() + `</s:Header>` +
		`<s:Body>` + body + `</s:Body></s:Envelope>`
}

func xmlEscape(value string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(value))
	return buf.String()
}

// ---- response parsing ------------------------------------------------------

type getDeviceInformationResponse struct {
	Body struct {
		Response struct {
			Manufacturer    string `xml:"Manufacturer"`
			Model           string `xml:"Model"`
			FirmwareVersion string `xml:"FirmwareVersion"`
			SerialNumber    string `xml:"SerialNumber"`
			HardwareID      string `xml:"HardwareId"`
		} `xml:"GetDeviceInformationResponse"`
	} `xml:"Body"`
}

func parseDeviceInfo(data []byte) DeviceInfo {
	var parsed getDeviceInformationResponse
	_ = xml.Unmarshal(data, &parsed)
	return DeviceInfo{
		Manufacturer:    strings.TrimSpace(parsed.Body.Response.Manufacturer),
		Model:           strings.TrimSpace(parsed.Body.Response.Model),
		FirmwareVersion: strings.TrimSpace(parsed.Body.Response.FirmwareVersion),
		SerialNumber:    strings.TrimSpace(parsed.Body.Response.SerialNumber),
		HardwareID:      strings.TrimSpace(parsed.Body.Response.HardwareID),
	}
}

type getCapabilitiesResponse struct {
	Body struct {
		Response struct {
			Capabilities struct {
				Device struct {
					XAddr string `xml:"XAddr"`
				} `xml:"Device"`
				Media struct {
					XAddr string `xml:"XAddr"`
				} `xml:"Media"`
			} `xml:"Capabilities"`
		} `xml:"GetCapabilitiesResponse"`
	} `xml:"Body"`
}

func parseMediaXAddr(data []byte) string {
	var parsed getCapabilitiesResponse
	_ = xml.Unmarshal(data, &parsed)
	return strings.TrimSpace(parsed.Body.Response.Capabilities.Media.XAddr)
}

// deriveMediaXAddr guesses the media service URL from the device service URL.
func deriveMediaXAddr(endpoint string) string {
	if strings.Contains(endpoint, "device_service") {
		return strings.Replace(endpoint, "device_service", "media_service", 1)
	}
	return ""
}

type getProfilesResponse struct {
	Body struct {
		Response struct {
			Profiles []struct {
				Token string `xml:"token,attr"`
				Name  string `xml:"Name"`
			} `xml:"Profiles"`
		} `xml:"GetProfilesResponse"`
	} `xml:"Body"`
}

func parseProfiles(data []byte) []Profile {
	var parsed getProfilesResponse
	_ = xml.Unmarshal(data, &parsed)
	profiles := make([]Profile, 0, len(parsed.Body.Response.Profiles))
	for _, item := range parsed.Body.Response.Profiles {
		token := strings.TrimSpace(item.Token)
		if token == "" {
			continue
		}
		profiles = append(profiles, Profile{Token: token, Name: strings.TrimSpace(item.Name)})
	}
	return profiles
}

type getStreamURIResponse struct {
	Body struct {
		Response struct {
			MediaURI struct {
				URI string `xml:"Uri"`
			} `xml:"MediaUri"`
		} `xml:"GetStreamUriResponse"`
	} `xml:"Body"`
}

func parseStreamURI(data []byte) string {
	var parsed getStreamURIResponse
	_ = xml.Unmarshal(data, &parsed)
	return strings.TrimSpace(parsed.Body.Response.MediaURI.URI)
}

type soapFaultEnvelope struct {
	Body struct {
		Fault struct {
			Code struct {
				Value string `xml:"Value"`
			} `xml:"Code"`
			Reason struct {
				Text string `xml:"Text"`
			} `xml:"Reason"`
		} `xml:"Fault"`
	} `xml:"Body"`
}

// soapFaultMessage extracts a human-readable message from a SOAP Fault body.
func soapFaultMessage(data []byte) string {
	if !bytes.Contains(data, []byte("Fault")) {
		return ""
	}
	var parsed soapFaultEnvelope
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return ""
	}
	reason := strings.TrimSpace(parsed.Body.Fault.Reason.Text)
	if reason == "" {
		return ""
	}
	code := strings.TrimSpace(parsed.Body.Fault.Code.Value)
	if code != "" {
		return code + ": " + reason
	}
	return reason
}

// RedactURI hides userinfo passwords and secret query parameters in a stream URI.
func RedactURI(raw string) string {
	if raw == "" || !strings.Contains(raw, "://") {
		return raw
	}
	idx := strings.Index(raw, "://")
	scheme, rest := raw[:idx+3], raw[idx+3:]
	base, query, hasQuery := strings.Cut(rest, "?")
	if at := strings.LastIndex(base, "@"); at >= 0 {
		userinfo, host := base[:at], base[at+1:]
		if colon := strings.Index(userinfo, ":"); colon >= 0 {
			userinfo = userinfo[:colon] + ":***"
		}
		base = userinfo + "@" + host
	}
	if hasQuery && query != "" {
		parts := strings.Split(query, "&")
		for i, part := range parts {
			key := part
			if eq := strings.Index(part, "="); eq >= 0 {
				key = part[:eq]
			}
			switch strings.ToLower(key) {
			case "password", "pass", "pwd", "token", "secret", "key":
				parts[i] = key + "=***"
			}
		}
		return scheme + base + "?" + strings.Join(parts, "&")
	}
	if hasQuery {
		return scheme + base + "?"
	}
	return scheme + base
}
