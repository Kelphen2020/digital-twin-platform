package onvif

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

// DefaultDiscoveryTarget is the WS-Discovery IPv4 multicast group.
const DefaultDiscoveryTarget = "239.255.255.250:3702"

const discoveryProbeAction = "http://schemas.xmlsoap.org/ws/2005/04/discovery/Probe"

// DiscoveredDevice is one device that answered a WS-Discovery Probe.
type DiscoveredDevice struct {
	Endpoint string   `json:"endpoint,omitempty"`
	XAddrs   []string `json:"xaddrs"`
	Scopes   string   `json:"scopes,omitempty"`
	Types    string   `json:"types,omitempty"`
}

// buildProbe builds a WS-Discovery Probe for ONVIF NetworkVideoTransmitters.
func buildProbe() string {
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		idBytes = []byte("0000000000000000")
	}
	messageID := "urn:uuid:" + hex.EncodeToString(idBytes)
	return `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" ` +
		`xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" ` +
		`xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery" ` +
		`xmlns:dn="http://www.onvif.org/ver10/network/wsdl">` +
		`<s:Header><a:Action s:mustUnderstand="1">` + discoveryProbeAction + `</a:Action>` +
		`<a:MessageID>` + messageID + `</a:MessageID>` +
		`<a:ReplyTo><a:Address>http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</a:Address></a:ReplyTo>` +
		`<a:To s:mustUnderstand="1">urn:schemas-xmlsoap-org:ws:2005:04:discovery</a:To></s:Header>` +
		`<s:Body><d:Probe><d:Types>dn:NetworkVideoTransmitter</d:Types></d:Probe></s:Body></s:Envelope>`
}

type probeMatch struct {
	EndpointReference struct {
		Address string `xml:"Address"`
	} `xml:"EndpointReference"`
	Types  string `xml:"Types"`
	Scopes string `xml:"Scopes"`
	XAddrs string `xml:"XAddrs"`
}

type probeMatchesEnvelope struct {
	Body struct {
		ProbeMatches struct {
			ProbeMatch []probeMatch `xml:"ProbeMatch"`
		} `xml:"ProbeMatches"`
		ProbeMatch probeMatch `xml:"ProbeMatch"`
	} `xml:"Body"`
}

// parseProbeMatches extracts devices from a WS-Discovery ProbeMatches message.
func parseProbeMatches(data []byte) []DiscoveredDevice {
	var parsed probeMatchesEnvelope
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return nil
	}
	matches := parsed.Body.ProbeMatches.ProbeMatch
	if len(matches) == 0 && (parsed.Body.ProbeMatch.XAddrs != "" || parsed.Body.ProbeMatch.EndpointReference.Address != "") {
		matches = []probeMatch{parsed.Body.ProbeMatch}
	}
	out := make([]DiscoveredDevice, 0, len(matches))
	for _, match := range matches {
		xaddrs := strings.Fields(match.XAddrs)
		if len(xaddrs) == 0 && strings.TrimSpace(match.EndpointReference.Address) == "" {
			continue
		}
		endpoint := strings.TrimSpace(match.EndpointReference.Address)
		if len(xaddrs) > 0 {
			endpoint = xaddrs[0]
		}
		out = append(out, DiscoveredDevice{
			Endpoint: endpoint,
			XAddrs:   xaddrs,
			Scopes:   strings.TrimSpace(match.Scopes),
			Types:    strings.TrimSpace(match.Types),
		})
	}
	return out
}

// Discover sends a WS-Discovery Probe and collects ProbeMatches until the
// timeout expires or ctx is cancelled. target defaults to the IPv4 multicast
// group (tests pass a unicast address instead).
func Discover(ctx context.Context, target string, timeout time.Duration) ([]DiscoveredDevice, error) {
	if strings.TrimSpace(target) == "" {
		target = DefaultDiscoveryTarget
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	addr, err := net.ResolveUDPAddr("udp4", target)
	if err != nil {
		return nil, fmt.Errorf("resolve discovery target: %w", err)
	}
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil, fmt.Errorf("open discovery socket: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.WriteTo([]byte(buildProbe()), addr); err != nil {
		return nil, fmt.Errorf("send discovery probe: %w", err)
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetReadDeadline(deadline)

	seen := make(map[string]bool)
	devices := make([]DiscoveredDevice, 0, 4)
	buf := make([]byte, 64*1024)
	for {
		select {
		case <-ctx.Done():
			return finishDiscovery(devices), nil
		default:
		}
		n, _, readErr := conn.ReadFrom(buf)
		if readErr != nil {
			var netErr net.Error
			if errors.As(readErr, &netErr) && netErr.Timeout() {
				break
			}
			if ctx.Err() != nil {
				break
			}
			return finishDiscovery(devices), fmt.Errorf("read discovery response: %w", readErr)
		}
		for _, device := range parseProbeMatches(buf[:n]) {
			if device.Endpoint == "" || seen[device.Endpoint] {
				continue
			}
			seen[device.Endpoint] = true
			devices = append(devices, device)
		}
	}
	return finishDiscovery(devices), nil
}

// finishDiscovery sorts devices by endpoint for deterministic output.
func finishDiscovery(devices []DiscoveredDevice) []DiscoveredDevice {
	sort.Slice(devices, func(i, j int) bool { return devices[i].Endpoint < devices[j].Endpoint })
	return devices
}
