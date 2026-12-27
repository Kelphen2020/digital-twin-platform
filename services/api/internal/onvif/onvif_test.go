package onvif

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeOnvif is a minimal SOAP device + media service used to exercise the
// client end to end.
type fakeOnvif struct {
	base          string
	mu            sync.Mutex
	lastHeader    string
	lastBody      string
	noMediaCaps   bool
	requireDigest bool
	digestOK      bool
}

func (f *fakeOnvif) handler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.lastBody = string(body)
	f.lastHeader = bodyHeader(string(body))
	f.mu.Unlock()

	// WS-Security digest validation (username=admin, password=secret).
	if f.requireDigest && strings.Contains(string(body), "UsernameToken") {
		user, digest, nonceB64, created := extractSecurity(string(body))
		nonce, _ := base64.StdEncoding.DecodeString(nonceB64)
		hash := sha1.New()
		hash.Write(nonce)
		hash.Write([]byte(created))
		hash.Write([]byte("secret"))
		expected := base64.StdEncoding.EncodeToString(hash.Sum(nil))
		f.mu.Lock()
		f.digestOK = user == "admin" && digest == expected && created != ""
		f.mu.Unlock()
		if !f.digestOK {
			writeSOAPFault(w, "ter:NotAuthorized", "wrong WS-Security digest")
			return
		}
	}
	text := string(body)
	mediaURL := f.base + "/onvif/media_service"
	switch {
	case strings.Contains(text, "GetDeviceInformation"):
		writeSOAP(w, `<tds:GetDeviceInformationResponse xmlns:tds="http://www.onvif.org/ver10/device/wsdl"><tds:Manufacturer>Acme</tds:Manufacturer><tds:Model>CAM-X1</tds:Model><tds:FirmwareVersion>1.2.3</tds:FirmwareVersion><tds:SerialNumber>SN-0001</tds:SerialNumber><tds:HardwareId>HW-7</tds:HardwareId></tds:GetDeviceInformationResponse>`)
	case strings.Contains(text, "GetCapabilities"):
		if f.noMediaCaps {
			writeSOAP(w, `<tds:GetCapabilitiesResponse xmlns:tds="http://www.onvif.org/ver10/device/wsdl"><tds:Capabilities><tt:Device xmlns:tt="http://www.onvif.org/ver10/schema"><tt:XAddr>`+f.base+`/onvif/device_service</tt:XAddr></tt:Device></tds:Capabilities></tds:GetCapabilitiesResponse>`)
			return
		}
		writeSOAP(w, `<tds:GetCapabilitiesResponse xmlns:tds="http://www.onvif.org/ver10/device/wsdl"><tds:Capabilities><tt:Media xmlns:tt="http://www.onvif.org/ver10/schema"><tt:XAddr>`+mediaURL+`</tt:XAddr></tt:Media><tt:Device xmlns:tt="http://www.onvif.org/ver10/schema"><tt:XAddr>`+f.base+`/onvif/device_service</tt:XAddr></tt:Device></tds:Capabilities></tds:GetCapabilitiesResponse>`)
	case strings.Contains(text, "GetProfiles"):
		writeSOAP(w, `<trt:GetProfilesResponse xmlns:trt="http://www.onvif.org/ver10/media/wsdl"><trt:Profiles token="main" fixed="true"><tt:Name xmlns:tt="http://www.onvif.org/ver10/schema">MainStream</tt:Name></trt:Profiles><trt:Profiles token="sub" fixed="true"><tt:Name xmlns:tt="http://www.onvif.org/ver10/schema">SubStream</tt:Name></trt:Profiles></trt:GetProfilesResponse>`)
	case strings.Contains(text, "GetStreamUri"):
		if strings.Contains(text, ">sub<") {
			writeSOAP(w, `<trt:GetStreamUriResponse xmlns:trt="http://www.onvif.org/ver10/media/wsdl"><trt:MediaUri><tt:Uri xmlns:tt="http://www.onvif.org/ver10/schema">rtsp://10.0.0.5:554/Streaming/Channels/102</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse>`)
			return
		}
		writeSOAP(w, `<trt:GetStreamUriResponse xmlns:trt="http://www.onvif.org/ver10/media/wsdl"><trt:MediaUri><tt:Uri xmlns:tt="http://www.onvif.org/ver10/schema">rtsp://10.0.0.5:554/Streaming/Channels/101?token=secret&amp;user=1</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse>`)
	default:
		writeSOAPFault(w, "ter:ActionNotSupported", "unknown action")
	}
}

func writeSOAP(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/soap+xml")
	_, _ = w.Write([]byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body>` + body + `</s:Body></s:Envelope>`))
}

func writeSOAPFault(w http.ResponseWriter, code, reason string) {
	w.Header().Set("Content-Type", "application/soap+xml")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><s:Fault><s:Code><s:Value>` + code + `</s:Value></s:Code><s:Reason><s:Text xml:lang="en">` + reason + `</s:Text></s:Reason></s:Fault></s:Body></s:Envelope>`))
}

func bodyHeader(body string) string {
	start := strings.Index(body, "<s:Header>")
	end := strings.Index(body, "</s:Header>")
	if start < 0 || end < 0 {
		return ""
	}
	return body[start:end]
}

var (
	reUser    = regexp.MustCompile(`<wsse:Username>([^<]*)</wsse:Username>`)
	rePass    = regexp.MustCompile(`<wsse:Password[^>]*>([^<]*)</wsse:Password>`)
	reNonce   = regexp.MustCompile(`<wsse:Nonce[^>]*>([^<]*)</wsse:Nonce>`)
	reCreated = regexp.MustCompile(`<wsu:Created>([^<]*)</wsu:Created>`)
)

func extractSecurity(body string) (user, digest, nonce, created string) {
	if m := reUser.FindStringSubmatch(body); len(m) == 2 {
		user = m[1]
	}
	if m := rePass.FindStringSubmatch(body); len(m) == 2 {
		digest = m[1]
	}
	if m := reNonce.FindStringSubmatch(body); len(m) == 2 {
		nonce = m[1]
	}
	if m := reCreated.FindStringSubmatch(body); len(m) == 2 {
		created = m[1]
	}
	return
}

func TestProbeSuccessWithWSSecurity(t *testing.T) {
	fake := &fakeOnvif{requireDigest: true}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	fake.base = server.URL

	client := NewClient(3 * time.Second)
	result, err := client.Probe(context.Background(), server.URL+"/onvif/device_service", "admin", "secret")
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if !fake.digestOK {
		t.Fatal("WS-Security digest was not accepted by the fake device")
	}
	if result.Device.Manufacturer != "Acme" || result.Device.Model != "CAM-X1" || result.Device.SerialNumber != "SN-0001" {
		t.Fatalf("unexpected device info: %+v", result.Device)
	}
	if result.MediaXAddr != server.URL+"/onvif/media_service" {
		t.Fatalf("unexpected media xaddr: %q", result.MediaXAddr)
	}
	if len(result.Profiles) != 2 || result.Profiles[0].Token != "main" || result.Profiles[1].Name != "SubStream" {
		t.Fatalf("unexpected profiles: %+v", result.Profiles)
	}
	if result.StreamURI != "rtsp://10.0.0.5:554/Streaming/Channels/101?token=secret&user=1" {
		t.Fatalf("unexpected stream uri: %q", result.StreamURI)
	}
	if result.Profiles[1].StreamURI != "rtsp://10.0.0.5:554/Streaming/Channels/102" {
		t.Fatalf("second profile uri wrong: %+v", result.Profiles[1])
	}
}

func TestProbeAnonymousAndBadDigest(t *testing.T) {
	fake := &fakeOnvif{}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	fake.base = server.URL
	client := NewClient(3 * time.Second)

	// Anonymous probe sends no WS-Security header.
	if _, err := client.Probe(context.Background(), server.URL+"/onvif/device_service", "", ""); err != nil {
		t.Fatalf("anonymous probe: %v", err)
	}
	if strings.Contains(fake.lastHeader, "UsernameToken") {
		t.Fatal("anonymous probe must not send a security header")
	}

	// Wrong password → fake returns a SOAP fault.
	fake.requireDigest = true
	_, err := client.Probe(context.Background(), server.URL+"/onvif/device_service", "admin", "wrong")
	if err == nil || !strings.Contains(err.Error(), "SOAP fault") || !strings.Contains(err.Error(), "NotAuthorized") {
		t.Fatalf("expected SOAP fault for bad credentials, got %v", err)
	}
}

func TestProbeErrors(t *testing.T) {
	client := NewClient(time.Second)
	if _, err := client.Probe(context.Background(), "", "", ""); err == nil {
		t.Fatal("empty endpoint should fail")
	}
	if _, err := client.Probe(context.Background(), "ftp://x", "", ""); err == nil {
		t.Fatal("non-http endpoint should fail")
	}
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not here", http.StatusNotFound)
	}))
	defer notFound.Close()
	if _, err := client.Probe(context.Background(), notFound.URL+"/onvif/device_service", "", ""); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("expected HTTP 404 error, got %v", err)
	}

	// Batch fetch of stream URIs that always fails should surface an error.
	noURI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), "GetDeviceInformation"):
			writeSOAP(w, `<tds:GetDeviceInformationResponse><Manufacturer>Acme</Manufacturer><Model>X</Model></tds:GetDeviceInformationResponse>`)
		case strings.Contains(string(body), "GetCapabilities"):
			writeSOAP(w, `<tds:GetCapabilitiesResponse><Capabilities><Media><XAddr>`+`http://`+r.Host+`/media`+`</XAddr></Media></Capabilities></tds:GetCapabilitiesResponse>`)
		case strings.Contains(string(body), "GetProfiles"):
			writeSOAP(w, `<trt:GetProfilesResponse><trt:Profiles token="p1"><tt:Name>Main</tt:Name></trt:Profiles></trt:GetProfilesResponse>`)
		default:
			writeSOAPFault(w, "ter:ActionNotSupported", "no stream uri")
		}
	}))
	defer noURI.Close()
	if _, err := client.Probe(context.Background(), noURI.URL+"/onvif/device_service", "", ""); err == nil || !strings.Contains(err.Error(), "GetStreamUri") {
		t.Fatalf("expected GetStreamUri error, got %v", err)
	}
}

func TestCapabilitiesMediaFallback(t *testing.T) {
	fake := &fakeOnvif{noMediaCaps: true}
	server := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer server.Close()
	fake.base = server.URL
	result, err := NewClient(time.Second).Probe(context.Background(), server.URL+"/onvif/device_service", "", "")
	if err != nil {
		t.Fatalf("probe with derived media xaddr: %v", err)
	}
	if result.MediaXAddr != server.URL+"/onvif/media_service" {
		t.Fatalf("media xaddr not derived: %q", result.MediaXAddr)
	}
}

func TestParsers(t *testing.T) {
	info := parseDeviceInfo([]byte(`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><tds:GetDeviceInformationResponse xmlns:tds="http://www.onvif.org/ver10/device/wsdl"><tds:Manufacturer> M </tds:Manufacturer><tds:Model>D</tds:Model><tds:FirmwareVersion>v1</tds:FirmwareVersion></tds:GetDeviceInformationResponse></s:Body></s:Envelope>`))
	if info.Manufacturer != "M" || info.Model != "D" || info.FirmwareVersion != "v1" {
		t.Fatalf("parseDeviceInfo: %+v", info)
	}
	if got := parseMediaXAddr([]byte(`<s:Envelope><s:Body><GetCapabilitiesResponse><Capabilities><Media><XAddr>http://m/onvif</XAddr></Media></Capabilities></GetCapabilitiesResponse></s:Body></s:Envelope>`)); got != "http://m/onvif" {
		t.Fatalf("parseMediaXAddr = %q", got)
	}
	profiles := parseProfiles([]byte(`<s:Envelope><s:Body><GetProfilesResponse><Profiles token="a"><Name>A</Name></Profiles><Profiles token=""><Name>skip</Name></Profiles></GetProfilesResponse></s:Body></s:Envelope>`))
	if len(profiles) != 1 || profiles[0].Token != "a" || profiles[0].Name != "A" {
		t.Fatalf("parseProfiles: %+v", profiles)
	}
	if got := parseStreamURI([]byte(`<s:Envelope><s:Body><GetStreamUriResponse><MediaUri><Uri>rtsp://h/s</Uri></MediaUri></GetStreamUriResponse></s:Body></s:Envelope>`)); got != "rtsp://h/s" {
		t.Fatalf("parseStreamURI = %q", got)
	}
	if got := soapFaultMessage([]byte(`<s:Envelope><s:Body><s:Fault><s:Code><s:Value>ter:NotAuthorized</s:Value></s:Code><s:Reason><s:Text>bad creds</s:Text></s:Reason></s:Fault></s:Body></s:Envelope>`)); got != "ter:NotAuthorized: bad creds" {
		t.Fatalf("soapFaultMessage = %q", got)
	}
	if got := soapFaultMessage([]byte(`<s:Envelope><s:Body><ok/></s:Body></s:Envelope>`)); got != "" {
		t.Fatalf("non-fault should be empty: %q", got)
	}
	if deriveMediaXAddr("http://h/onvif/device_service") != "http://h/onvif/media_service" || deriveMediaXAddr("http://h/x") != "" {
		t.Fatal("deriveMediaXAddr wrong")
	}
}

func TestPasswordDigest(t *testing.T) {
	// Known vector: nonce, created, password → sha1(nonce+created+password).
	nonce := []byte("nonce-1234567890")
	created := "2026-12-27T16:00:00Z"
	digest := PasswordDigest(nonce, created, "secret")
	hash := sha1.New()
	hash.Write(nonce)
	hash.Write([]byte(created))
	hash.Write([]byte("secret"))
	if want := base64.StdEncoding.EncodeToString(hash.Sum(nil)); digest != want {
		t.Fatalf("digest mismatch: %s != %s", digest, want)
	}
	if PasswordDigest(nonce, created, "other") == digest {
		t.Fatal("different passwords must produce different digests")
	}
}

func TestRedactURI(t *testing.T) {
	cases := map[string]string{
		"rtsp://admin:secret@10.0.0.5:554/live": "rtsp://admin:***@10.0.0.5:554/live",
		"rtsp://10.0.0.5/live":                  "rtsp://10.0.0.5/live",
		"rtsp://10.0.0.5/live?token=abc&user=1": "rtsp://10.0.0.5/live?token=***&user=1",
		"https://h/x?password=p&key=k&x=1":      "https://h/x?password=***&key=***&x=1",
		"":                                      "",
		"not-a-uri":                             "not-a-uri",
	}
	for in, want := range cases {
		if got := RedactURI(in); got != want {
			t.Fatalf("RedactURI(%q)=%q want %q", in, got, want)
		}
	}
}

func TestDiscoverAgainstFakeResponder(t *testing.T) {
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer server.Close()
	reply := `<?xml version="1.0"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery"><s:Body><d:ProbeMatches><d:ProbeMatch><a:EndpointReference><a:Address>urn:uuid:dev-1</a:Address></a:EndpointReference><d:Types>dn:NetworkVideoTransmitter</d:Types><d:Scopes>onvif://www.onvif.org/name/CAM1</d:Scopes><d:XAddrs>http://127.0.0.1:9001/onvif/device_service http://127.0.0.1:9002/onvif/device_service</d:XAddrs></d:ProbeMatch></d:ProbeMatches></s:Body></s:Envelope>`
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 8192)
		n, addr, readErr := server.ReadFromUDP(buf)
		if readErr != nil || n == 0 {
			return
		}
		if !strings.Contains(string(buf[:n]), "Probe") {
			return
		}
		_, _ = server.WriteToUDP([]byte(reply), addr)
	}()
	devices, err := Discover(context.Background(), server.LocalAddr().String(), 1500*time.Millisecond)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	<-done
	if len(devices) != 1 {
		t.Fatalf("expected 1 device, got %+v", devices)
	}
	if devices[0].Endpoint != "http://127.0.0.1:9001/onvif/device_service" || len(devices[0].XAddrs) != 2 {
		t.Fatalf("unexpected discovered device: %+v", devices[0])
	}
	if !strings.Contains(devices[0].Scopes, "CAM1") {
		t.Fatalf("scopes lost: %+v", devices[0])
	}
}

func TestDiscoverEmptyAndInvalid(t *testing.T) {
	// Nobody answers → empty result, no error.
	devices, err := Discover(context.Background(), "127.0.0.1:1", 200*time.Millisecond)
	if err != nil {
		t.Fatalf("discover with no responder should not error: %v", err)
	}
	if len(devices) != 0 {
		t.Fatalf("expected no devices: %+v", devices)
	}
	if _, err := Discover(context.Background(), "not-an-address::x", time.Second); err == nil {
		t.Fatal("invalid target should fail")
	}
	if parsed := parseProbeMatches([]byte("not xml")); parsed != nil {
		t.Fatalf("invalid xml should yield nil: %+v", parsed)
	}
	// Single ProbeMatch (non-array) body variant.
	single := `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body><d:ProbeMatch xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery"><d:XAddrs>http://h/onvif/device_service</d:XAddrs></d:ProbeMatch></s:Body></s:Envelope>`
	if got := parseProbeMatches([]byte(single)); len(got) != 1 || got[0].Endpoint != "http://h/onvif/device_service" {
		t.Fatalf("single probe match parse: %+v", got)
	}
	if probe := buildProbe(); !strings.Contains(probe, "NetworkVideoTransmitter") || !strings.Contains(probe, "Probe") {
		t.Fatalf("probe message malformed: %s", probe)
	}
}

// Ensure XML namespace prefixes still deserialize through encoding/xml (guards
// against accidental struct-tag changes).
func TestXMLRootTolerance(t *testing.T) {
	var out struct {
		Body struct {
			Value string `xml:"Value"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal([]byte(`<env:Envelope xmlns:env="urn:x"><env:Body><ns:Value>ok</ns:Value></env:Body></env:Envelope>`), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Body.Value != "ok" {
		t.Fatalf("local-name matching broken: %+v", out)
	}
}
