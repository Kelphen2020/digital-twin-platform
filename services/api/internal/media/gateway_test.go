package media_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/media"
	"digital-twin-platform/api/internal/model"
)

func TestValidProtocol(t *testing.T) {
	for _, p := range []string{"rtsp", "hls", "file", "test"} {
		if !media.ValidProtocol(p) {
			t.Fatalf("%s should be valid", p)
		}
	}
	for _, p := range []string{"", "http", "rtmp", "ftp", "RTSP"} {
		if media.ValidProtocol(p) {
			t.Fatalf("%q should be rejected", p)
		}
	}
}

func TestRedactURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"rtsp://admin:secret@10.0.0.1:554/stream", "rtsp://admin:***@10.0.0.1:554/stream"},
		{"rtsp://10.0.0.1/stream", "rtsp://10.0.0.1/stream"},
		{"http://host/hls/live.m3u8?token=abc&user=1", "http://host/hls/live.m3u8?token=***&user=1"},
		{"https://host/x?password=p&key=k", "https://host/x?password=***&key=***"},
		{"testsrc2", "testsrc2"},
		{"", ""},
	}
	for _, c := range cases {
		if got := media.RedactURL(c.in); got != c.want {
			t.Fatalf("RedactURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func requireFFmpeg(t *testing.T) *media.Gateway {
	t.Helper()
	gw := media.New(media.Config{HLSRoot: t.TempDir()})
	if !gw.Available() {
		t.Skip("ffmpeg is not available on this host")
	}
	return gw
}

// waitState polls until the camera reaches one of the wanted states.
func waitState(t *testing.T, gw *media.Gateway, cameraID string, timeout time.Duration, wanted ...string) media.Status {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last media.Status
	for time.Now().Before(deadline) {
		status, ok := gw.StatusOf(cameraID)
		if ok {
			last = status
			for _, want := range wanted {
				if status.State == want {
					return status
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("camera %s never reached %v; last=%+v", cameraID, wanted, last)
	return last
}

// P53: a test source must be pulled by ffmpeg and republished as a playable HLS playlist.
func TestGatewayTestSourcePublishesHLS(t *testing.T) {
	gw := requireFFmpeg(t)
	defer gw.Close()

	root := gw.HLSRoot()
	gw.Apply(media.Source{CameraID: "cam_test", Protocol: media.ProtocolTest, URL: "testsrc2"})
	status := waitState(t, gw, "cam_test", 25*time.Second, media.StateLive, media.StateError)
	if status.State != media.StateLive {
		t.Fatalf("gateway failed to go live: %+v", status)
	}
	if status.HLSURL != "/hls/cam_test/index.m3u8" {
		t.Fatalf("unexpected hls url %q", status.HLSURL)
	}
	playlistPath := filepath.Join(root, "cam_test", "index.m3u8")
	playlist, err := os.ReadFile(playlistPath)
	if err != nil {
		t.Fatalf("read playlist: %v", err)
	}
	if !strings.Contains(string(playlist), "#EXTM3U") || !strings.Contains(string(playlist), "#EXTINF") {
		t.Fatalf("playlist is not valid HLS: %s", string(playlist))
	}
	segments, _ := filepath.Glob(filepath.Join(root, "cam_test", "seg_*.ts"))
	if len(segments) == 0 {
		t.Fatal("no HLS segments produced")
	}

	// Stopping removes the worker.
	gw.Stop("cam_test")
	if _, ok := gw.StatusOf("cam_test"); ok {
		t.Fatal("worker should be gone after Stop")
	}
}

// P53: a looping local file is a valid source (used for demos/tests without cameras).
func TestGatewayFileSource(t *testing.T) {
	gw := requireFFmpeg(t)
	defer gw.Close()

	// Produce a tiny mp4 with ffmpeg, then let the gateway loop it.
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")
	cmd := exec.Command("ffmpeg", "-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=15", "-t", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", clip)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot create test clip: %v (%s)", err, out)
	}
	// Generate a shareable test-camera id that matches the URL helper shape.
	gw.Apply(media.Source{CameraID: "cam_file", Protocol: media.ProtocolFile, URL: clip})
	status := waitState(t, gw, "cam_file", 25*time.Second, media.StateLive, media.StateError)
	if status.State != media.StateLive {
		t.Fatalf("file source did not go live: %+v", status)
	}
}

// P53: a broken source must surface as an error with a message and a restart count.
func TestGatewayBadSourceReportsError(t *testing.T) {
	gw := requireFFmpeg(t)
	defer gw.Close()
	gw.Apply(media.Source{CameraID: "cam_bad", Protocol: media.ProtocolFile, URL: filepath.Join(t.TempDir(), "missing.mp4")})
	status := waitState(t, gw, "cam_bad", 20*time.Second, media.StateError)
	if status.Error == "" {
		t.Fatalf("expected an error message: %+v", status)
	}
	if status.State == media.StateLive {
		t.Fatalf("broken source must not be live: %+v", status)
	}
}

// P53: ffprobe summarises a source for the admin UI.
func TestProbeTestSource(t *testing.T) {
	gw := requireFFmpeg(t)
	defer gw.Close()
	if _, err := exec.LookPath("ffprobe"); err != nil {
		if _, err2 := exec.LookPath("/opt/homebrew/bin/ffprobe"); err2 != nil {
			t.Skip("ffprobe is not available on this host")
		}
	}
	result := gw.Probe(context.Background(), media.ProtocolTest, "")
	if !result.OK {
		t.Fatalf("probe failed: %+v", result)
	}
	if result.Width != 1280 || result.Height != 720 {
		t.Fatalf("unexpected probe size: %+v", result)
	}
	if result.VideoCodec == "" {
		t.Fatalf("missing video codec: %+v", result)
	}

	bad := gw.Probe(context.Background(), media.ProtocolRTSP, "")
	if bad.OK || bad.Error == "" {
		t.Fatalf("probe without url should fail: %+v", bad)
	}
	unsupported := gw.Probe(context.Background(), "ftp", "ftp://x/y")
	if unsupported.OK {
		t.Fatal("unsupported protocol should fail")
	}
}

// P53: Start applies only cameras with a configured source.
func TestGatewayStartOnlyConfigured(t *testing.T) {
	gw := requireFFmpeg(t)
	defer gw.Close()
	empty := ""
	gw.Start([]model.Camera{
		{ID: "cam_none", StreamURL: &empty},
		{ID: "cam_src", SourceProtocol: "test", SourceURL: "testsrc2"},
	})
	if _, ok := gw.StatusOf("cam_none"); ok {
		t.Fatal("camera without source must not be started")
	}
	status := waitState(t, gw, "cam_src", 25*time.Second, media.StateLive, media.StateError)
	if status.State != media.StateLive {
		t.Fatalf("configured camera did not go live: %+v", status)
	}
}
