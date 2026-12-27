package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/gb28181"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/onvif"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

func newP56Server(t *testing.T, gb *gb28181.Adapter) (*httptest.Server, *store.Memory, *api.Server) {
	t.Helper()
	memory := store.NewMemory(3000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	server.SetOnvif(onvif.NewClient(2*time.Second), 2*time.Second)
	server.SetGB28181(gb)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		ts.Close()
		server.WaitForExports()
	})
	return ts, memory, server
}

// fakeOnvifAPI is an ONVIF device/media SOAP server for adapter endpoint tests.
type fakeOnvifAPI struct {
	mu      sync.Mutex
	lastRaw string
}

func (f *fakeOnvifAPI) handler(base string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.lastRaw = string(body)
		f.mu.Unlock()
		write := func(inner string) {
			w.Header().Set("Content-Type", "application/soap+xml")
			_, _ = w.Write([]byte(`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope"><s:Body>` + inner + `</s:Body></s:Envelope>`))
		}
		text := string(body)
		switch {
		case strings.Contains(text, "GetDeviceInformation"):
			write(`<tds:GetDeviceInformationResponse><tds:Manufacturer>Acme</tds:Manufacturer><tds:Model>CAM-X1</tds:Model><tds:FirmwareVersion>1.2.3</tds:FirmwareVersion><tds:SerialNumber>SN-0001</tds:SerialNumber><tds:HardwareId>HW-7</tds:HardwareId></tds:GetDeviceInformationResponse>`)
		case strings.Contains(text, "GetCapabilities"):
			write(`<tds:GetCapabilitiesResponse><tds:Capabilities><tt:Media><tt:XAddr>` + base + `/onvif/media_service</tt:XAddr></tt:Media></tds:Capabilities></tds:GetCapabilitiesResponse>`)
		case strings.Contains(text, "GetProfiles"):
			write(`<trt:GetProfilesResponse><trt:Profiles token="main"><tt:Name>MainStream</tt:Name></trt:Profiles><trt:Profiles token="sub"><tt:Name>SubStream</tt:Name></trt:Profiles></trt:GetProfilesResponse>`)
		case strings.Contains(text, "GetStreamUri"):
			if strings.Contains(text, ">sub<") {
				write(`<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>rtsp://10.0.0.5:554/Streaming/Channels/102</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse>`)
				return
			}
			write(`<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>rtsp://10.0.0.5:554/Streaming/Channels/101?token=secret&amp;user=1</tt:Uri></trt:MediaUri></trt:GetStreamUriResponse>`)
		default:
			http.Error(w, "unknown action", http.StatusBadRequest)
		}
	}
}

func TestOnvifProbeAndApply(t *testing.T) {
	ts, memory, _ := newP56Server(t, nil)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	fake := &fakeOnvifAPI{}
	device := httptest.NewServer(nil)
	device.Config.Handler = fake.handler(device.URL)
	defer device.Close()
	endpoint := device.URL + "/onvif/device_service"

	// Probe returns identity + redacted stream URIs.
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/onvif/probe", admin, map[string]any{
		"endpoint": endpoint, "username": "admin", "password": "secret",
	})
	if status != http.StatusOK {
		t.Fatalf("probe: %d %s", status, body)
	}
	var probe struct {
		Device struct {
			Manufacturer string `json:"manufacturer"`
			Model        string `json:"model"`
			SerialNumber string `json:"serial_number"`
		} `json:"device"`
		MediaXAddr string `json:"media_xaddr"`
		StreamURI  string `json:"stream_uri"`
		Profiles   []struct {
			Token     string `json:"token"`
			Name      string `json:"name"`
			StreamURI string `json:"stream_uri"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		t.Fatalf("decode probe: %v", err)
	}
	if probe.Device.Manufacturer != "Acme" || probe.Device.Model != "CAM-X1" || probe.Device.SerialNumber != "SN-0001" {
		t.Fatalf("unexpected device: %+v", probe.Device)
	}
	if len(probe.Profiles) != 2 || probe.Profiles[0].Token != "main" || probe.Profiles[1].Name != "SubStream" {
		t.Fatalf("unexpected profiles: %+v", probe.Profiles)
	}
	if probe.MediaXAddr != device.URL+"/onvif/media_service" {
		t.Fatalf("media xaddr: %q", probe.MediaXAddr)
	}
	if !strings.Contains(probe.StreamURI, "token=***") || strings.Contains(probe.StreamURI, "secret") {
		t.Fatalf("stream URI not redacted: %q", probe.StreamURI)
	}
	if !strings.Contains(fake.lastRaw, "UsernameToken") || !strings.Contains(fake.lastRaw, "<wsse:Username>admin</wsse:Username>") {
		t.Fatalf("WS-Security header missing from probe request")
	}

	// Bad endpoint → 502; empty → 400; viewer → 403.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/onvif/probe", admin, map[string]any{"endpoint": "http://127.0.0.1:1/onvif/device_service"}); status != http.StatusBadGateway {
		t.Fatalf("unreachable probe should be 502, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/onvif/probe", admin, map[string]any{"endpoint": ""}); status != http.StatusBadRequest {
		t.Fatalf("empty endpoint should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/onvif/probe", viewer, map[string]any{"endpoint": endpoint}); status != http.StatusForbidden {
		t.Fatalf("viewer probe should be 403, got %d", status)
	}

	// Apply the 'sub' profile: camera source becomes the RTSP URL with credentials.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/onvif/apply", admin, map[string]any{
		"endpoint": endpoint, "username": "admin", "password": "secret", "profile_token": "sub",
	})
	if status != http.StatusOK {
		t.Fatalf("apply: %d %s", status, body)
	}
	var applied struct {
		Camera struct {
			SourceURL      string  `json:"source_url"`
			SourceProtocol string  `json:"source_protocol"`
			StreamURL      *string `json:"stream_url"`
		} `json:"camera"`
		Onvif struct {
			Manufacturer string `json:"manufacturer"`
			Model        string `json:"model"`
			ProfileToken string `json:"profile_token"`
			ProfileName  string `json:"profile_name"`
			StreamURI    string `json:"stream_uri"`
		} `json:"onvif"`
	}
	if err := json.Unmarshal(body, &applied); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	wantSource := "rtsp://admin:secret@10.0.0.5:554/Streaming/Channels/102"
	if applied.Camera.SourceURL != wantSource || applied.Camera.SourceProtocol != "rtsp" {
		t.Fatalf("source not adopted: %+v (want %s)", applied.Camera, wantSource)
	}
	if applied.Camera.StreamURL == nil || *applied.Camera.StreamURL != "/hls/cam_001/index.m3u8" {
		t.Fatalf("stream_url should point to gateway playlist: %+v", applied.Camera.StreamURL)
	}
	if applied.Onvif.Model != "CAM-X1" || applied.Onvif.ProfileToken != "sub" || applied.Onvif.ProfileName != "SubStream" {
		t.Fatalf("onvif metadata wrong: %+v", applied.Onvif)
	}
	if strings.Contains(applied.Onvif.StreamURI, "secret@") {
		t.Fatalf("stored stream_uri must be redacted: %q", applied.Onvif.StreamURI)
	}
	if !strings.Contains(applied.Onvif.StreamURI, "admin:***@") {
		t.Fatalf("stored stream_uri should keep redacted user: %q", applied.Onvif.StreamURI)
	}

	// GET metadata; persisted in store.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_001/onvif", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"profile_token":"sub"`) {
		t.Fatalf("get onvif metadata: %d %s", status, body)
	}
	if _, found, _ := memory.GetOnvifDevice(store.WithTenant(context.Background(), "default"), "cam_001"); !found {
		t.Fatal("onvif metadata not persisted in store")
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/cameras/cam_002/onvif", admin, nil); status != http.StatusNotFound {
		t.Fatalf("missing onvif metadata should be 404, got %d", status)
	}

	// Unknown profile → 400; unknown camera → 404; viewer apply → 403.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/onvif/apply", admin, map[string]any{
		"endpoint": endpoint, "profile_token": "nope",
	}); status != http.StatusBadRequest {
		t.Fatalf("unknown profile should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_missing/onvif/apply", admin, map[string]any{"endpoint": endpoint}); status != http.StatusNotFound {
		t.Fatalf("unknown camera should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/cameras/cam_001/onvif/apply", viewer, map[string]any{"endpoint": endpoint}); status != http.StatusForbidden {
		t.Fatalf("viewer apply should be 403, got %d", status)
	}
}

func TestOnvifDiscoverEndpoint(t *testing.T) {
	ts, _, server := newP56Server(t, nil)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer udp.Close()
	reply := `<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:d="http://schemas.xmlsoap.org/ws/2005/04/discovery"><s:Body><d:ProbeMatches><d:ProbeMatch><d:XAddrs>http://127.0.0.1:9001/onvif/device_service</d:XAddrs><d:Scopes>onvif://www.onvif.org/name/CAM1</d:Scopes></d:ProbeMatch></d:ProbeMatches></s:Body></s:Envelope>`
	go func() {
		buf := make([]byte, 8192)
		for {
			n, addr, readErr := udp.ReadFromUDP(buf)
			if readErr != nil {
				return
			}
			if n > 0 {
				_, _ = udp.WriteToUDP([]byte(reply), addr)
			}
		}
	}()
	server.SetOnvifDiscoveryTarget(udp.LocalAddr().String())

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/onvif/discover", admin, map[string]any{"timeout_seconds": 1})
	if status != http.StatusOK {
		t.Fatalf("discover: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"items":[`) || !strings.Contains(string(body), "http://127.0.0.1:9001/onvif/device_service") {
		t.Fatalf("discover response missing device: %s", body)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/onvif/discover", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer discover should be 403, got %d", status)
	}
}

func fakeZLM(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index/api/getMediaList" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("secret") != "gwsecret" {
			http.Error(w, "bad secret", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":[
			{"app":"rtp","stream":"34020000001320000001_34020000001320000001","schema":"rtsp","url":"/rtsp/rtp/x","readerCount":1},
			{"app":"rtp","stream":"34020000001320000001_34020000001320000002","schema":"rtsp","readerCount":0}
		]}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestGB28181AdapterFlow(t *testing.T) {
	zlm := fakeZLM(t)
	adapter := gb28181.New(gb28181.Config{
		MediaAPI: zlm.URL, Secret: "gwsecret", RTSPBase: "rtsp://127.0.0.1:554", Timeout: 2 * time.Second,
	})
	ts, _, _ := newP56Server(t, adapter)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/gb28181/streams", viewer, nil)
	if status != http.StatusOK {
		t.Fatalf("list streams: %d %s", status, body)
	}
	if !strings.Contains(string(body), `"stream":"34020000001320000001_34020000001320000001"`) || !strings.Contains(string(body), `"total":2`) {
		t.Fatalf("unexpected streams payload: %s", body)
	}

	// Import the first stream onto cam_002.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/gb28181/import", admin, map[string]any{
		"camera_id": "cam_002", "app": "rtp", "stream": "34020000001320000001_34020000001320000001",
	})
	if status != http.StatusOK {
		t.Fatalf("import: %d %s", status, body)
	}
	var imported struct {
		Camera struct {
			SourceURL      string `json:"source_url"`
			SourceProtocol string `json:"source_protocol"`
		} `json:"camera"`
		Device struct {
			ID         string `json:"id"`
			DeviceID   string `json:"device_id"`
			ChannelID  string `json:"channel_id"`
			CameraCode string `json:"camera_code"`
			App        string `json:"app"`
			Stream     string `json:"stream"`
			SourceURI  string `json:"source_uri"`
		} `json:"device"`
	}
	if err := json.Unmarshal(body, &imported); err != nil {
		t.Fatalf("decode import: %v", err)
	}
	if imported.Camera.SourceProtocol != "rtsp" ||
		imported.Camera.SourceURL != "rtsp://127.0.0.1:554/rtp/34020000001320000001_34020000001320000001" {
		t.Fatalf("camera source not adopted from gateway: %+v", imported.Camera)
	}
	if imported.Device.DeviceID != "34020000001320000001" || imported.Device.ChannelID != "34020000001320000001" ||
		imported.Device.CameraCode != "CAM-002" || imported.Device.App != "rtp" {
		t.Fatalf("unexpected gb28181 device: %+v", imported.Device)
	}
	firstID := imported.Device.ID
	if firstID == "" {
		t.Fatal("device id missing")
	}

	// Re-import is idempotent (same binding ID, one row).
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/gb28181/import", admin, map[string]any{
		"camera_id": "cam_002", "app": "rtp", "stream": "34020000001320000001_34020000001320000001",
	})
	if status != http.StatusOK {
		t.Fatalf("re-import: %d %s", status, body)
	}
	_ = json.Unmarshal(body, &imported)
	if imported.Device.ID != firstID {
		t.Fatalf("re-import should reuse the binding: %s != %s", imported.Device.ID, firstID)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/gb28181/devices", viewer, nil)
	if status != http.StatusOK || strings.Count(string(body), `"camera_id":"cam_002"`) != 1 {
		t.Fatalf("devices list should contain one binding: %d %s", status, body)
	}

	// Errors.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/gb28181/import", admin, map[string]any{
		"camera_id": "cam_002", "app": "rtp", "stream": "missing",
	}); status != http.StatusNotFound {
		t.Fatalf("unknown stream should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/gb28181/import", admin, map[string]any{
		"camera_id": "cam_002",
	}); status != http.StatusBadRequest {
		t.Fatalf("missing fields should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/gb28181/import", viewer, map[string]any{
		"camera_id": "cam_002", "app": "rtp", "stream": "34020000001320000001_34020000001320000001",
	}); status != http.StatusForbidden {
		t.Fatalf("viewer import should be 403, got %d", status)
	}

	// Delete binding.
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/gb28181/devices/"+firstID, admin, nil); status != http.StatusOK {
		t.Fatalf("delete binding failed: %d", status)
	}
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/gb28181/devices/"+firstID, admin, nil); status != http.StatusNotFound {
		t.Fatalf("second delete should be 404, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/gb28181/devices", admin, nil)
	if status != http.StatusOK || strings.Contains(string(body), `"camera_id":"cam_002"`) {
		t.Fatalf("binding still listed after delete: %s", body)
	}
}

func TestGB28181NotConfigured(t *testing.T) {
	ts, _, _ := newP56Server(t, nil)
	admin := login(t, ts, "admin", "Admin@123456")
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/gb28181/streams", admin, nil)
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "gb28181_unavailable") {
		t.Fatalf("streams without adapter: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/gb28181/import", admin, map[string]any{
		"camera_id": "cam_001", "app": "rtp", "stream": "x",
	})
	if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "gb28181_unavailable") {
		t.Fatalf("import without adapter: %d %s", status, body)
	}
}
