package exports_test

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"digital-twin-platform/api/internal/exports"
)

// TestS3StoreRoundTrip runs against a real S3-compatible server (MinIO):
//
//	EXPORT_S3_TEST_ENDPOINT=http://127.0.0.1:19000 \
//	EXPORT_S3_TEST_BUCKET=dtp-test make test-api
func TestS3StoreRoundTrip(t *testing.T) {
	endpoint := os.Getenv("EXPORT_S3_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("EXPORT_S3_TEST_ENDPOINT not set; skipping S3 integration test")
	}
	bucket := os.Getenv("EXPORT_S3_TEST_BUCKET")
	if bucket == "" {
		bucket = "dtp-test"
	}
	store, err := exports.NewS3(exports.S3Config{
		Endpoint:  endpoint,
		Bucket:    bucket,
		Prefix:    "it",
		AccessKey: os.Getenv("EXPORT_S3_TEST_ACCESS_KEY"),
		SecretKey: os.Getenv("EXPORT_S3_TEST_SECRET_KEY"),
		PathStyle: true,
	})
	if err != nil {
		t.Fatalf("new s3 store: %v", err)
	}
	if err := store.EnsureBucket(); err != nil {
		t.Fatalf("ensure bucket: %v", err)
	}

	payload := []byte(`{"tenant":"default","counts":{"cameras":6},"note":"s3 集成测试"}`)
	size, err := store.Write("exp_s3_it", payload)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if size != int64(len(payload)) {
		t.Fatalf("size: got %d want %d", size, len(payload))
	}

	reader, _, err := store.Read("exp_s3_it")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("round trip mismatch:\n got %q\nwant %q", got, payload)
	}

	if err := store.Remove("exp_s3_it"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, _, err := store.Read("exp_s3_it"); !errors.Is(err, exports.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	// Deleting a missing object is not an error.
	if err := store.Remove("exp_s3_it"); err != nil {
		t.Fatalf("remove missing: %v", err)
	}
	if !strings.Contains(store.Describe(), bucket) {
		t.Fatalf("describe should mention the bucket, got %q", store.Describe())
	}
}

func TestS3StoreRejectsBadConfig(t *testing.T) {
	cases := []exports.S3Config{
		{Bucket: "b", AccessKey: "a", SecretKey: "s"},                    // no endpoint
		{Endpoint: "http://x", AccessKey: "a", SecretKey: "s"},           // no bucket
		{Endpoint: "http://x", Bucket: "b", SecretKey: "s"},              // no access key
		{Endpoint: "http://x", Bucket: "b", AccessKey: "a"},              // no secret
		{Endpoint: ":/bad", Bucket: "b", AccessKey: "a", SecretKey: "s"}, // unparsable
	}
	for i, cfg := range cases {
		if _, err := exports.NewS3(cfg); err == nil {
			t.Fatalf("case %d should be rejected", i)
		}
	}
}
