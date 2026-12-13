package exports

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3Config describes an S3-compatible bucket (AWS S3, MinIO, Ceph RGW, OSS...).
type S3Config struct {
	// Endpoint is the base URL without a trailing slash, e.g. http://minio:9000.
	Endpoint string
	Bucket   string
	// Prefix is prepended to object keys (optional, e.g. "exports/").
	Prefix    string
	AccessKey string
	SecretKey string
	// Region defaults to us-east-1; most S3-compatible servers accept that.
	Region string
	// PathStyle uses /bucket/key instead of bucket.host/key (required by MinIO).
	PathStyle bool
	// Timeout bounds each request; zero means 30s.
	Timeout time.Duration
}

// S3Store persists artifacts as objects in an S3-compatible bucket so replicas
// on different hosts can share them without a shared filesystem (P44.0).
//
// The client is deliberately small: only PUT/GET/DELETE with SigV4 signing, using
// the standard library, so the API keeps its two-dependency footprint.
type S3Store struct {
	cfg    S3Config
	client *http.Client
	base   *url.URL
}

// NewS3 creates an S3-backed artifact store. The bucket is created on first use.
func NewS3(cfg S3Config) (*S3Store, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if trimmed == "" {
		return nil, errors.New("s3 endpoint is required")
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("s3 bucket is required")
	}
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3 credentials are required")
	}
	base, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("parse s3 endpoint: %w", err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	cfg.Prefix = strings.Trim(cfg.Prefix, "/")
	return &S3Store{cfg: cfg, client: &http.Client{Timeout: cfg.Timeout}, base: base}, nil
}

// Describe reports the bucket for status output.
func (s *S3Store) Describe() string {
	if s.cfg.Prefix != "" {
		return "s3:" + s.cfg.Bucket + "/" + s.cfg.Prefix
	}
	return "s3:" + s.cfg.Bucket
}

// Write uploads the artifact.
func (s *S3Store) Write(jobID string, data []byte) (int64, error) {
	key, err := s.objectKey(jobID)
	if err != nil {
		return 0, err
	}
	status, _, err := s.do(http.MethodPut, key, data)
	if err != nil {
		return 0, err
	}
	if status/100 != 2 {
		return 0, fmt.Errorf("s3 put %s: status %d", key, status)
	}
	return int64(len(data)), nil
}

// Read downloads the artifact.
func (s *S3Store) Read(jobID string) (io.ReadCloser, int64, error) {
	key, err := s.objectKey(jobID)
	if err != nil {
		return nil, 0, err
	}
	status, body, err := s.do(http.MethodGet, key, nil)
	if err != nil {
		return nil, 0, err
	}
	if status == http.StatusNotFound {
		_ = body.Close()
		return nil, 0, ErrNotFound
	}
	if status/100 != 2 {
		_ = body.Close()
		return nil, 0, fmt.Errorf("s3 get %s: status %d", key, status)
	}
	return body, -1, nil
}

// Remove deletes the artifact; a missing object is not an error.
func (s *S3Store) Remove(jobID string) error {
	key, err := s.objectKey(jobID)
	if err != nil {
		return err
	}
	status, body, err := s.do(http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	_ = body.Close()
	// S3 returns 204 for a successful delete even when the key was absent.
	if status/100 != 2 && status != http.StatusNotFound {
		return fmt.Errorf("s3 delete %s: status %d", key, status)
	}
	return nil
}

// objectKey maps a job id to a bucket key.
func (s *S3Store) objectKey(jobID string) (string, error) {
	name, err := safeID(jobID)
	if err != nil {
		return "", err
	}
	name += ".json"
	if s.cfg.Prefix != "" {
		return s.cfg.Prefix + "/" + name, nil
	}
	return name, nil
}

// do performs one signed request and returns the status plus body.
func (s *S3Store) do(method, key string, payload []byte) (int, io.ReadCloser, error) {
	requestURL := s.objectURL(key)
	req, err := http.NewRequest(method, requestURL.String(), bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	if payload != nil {
		req.ContentLength = int64(len(payload))
	}
	signV4(req, payload, s.cfg, time.Now().UTC())

	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, resp.Body, nil
}

// objectURL builds the request URL respecting path-style vs virtual-host style.
func (s *S3Store) objectURL(key string) *url.URL {
	u := *s.base
	if s.cfg.PathStyle {
		u.Path = "/" + s.cfg.Bucket + "/" + escapePath(key)
		return &u
	}
	u.Host = s.cfg.Bucket + "." + u.Host
	u.Path = "/" + escapePath(key)
	return &u
}

// escapePath percent-encodes each path segment for the canonical URI.
func escapePath(key string) string {
	segments := strings.Split(key, "/")
	for i, segment := range segments {
		segments[i] = s3Escape(segment)
	}
	return strings.Join(segments, "/")
}

// s3Escape applies the URI encoding AWS expects (unreserved chars kept).
func s3Escape(value string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_.~"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if strings.IndexByte(unreserved, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// signV4 adds the SigV4 authorization headers to req.
func signV4(req *http.Request, payload []byte, cfg S3Config, now time.Time) {
	payloadHash := hexSHA256(payload)
	amzDate := now.Format("20060102T150405Z")
	shortDate := now.Format("20060102")

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	// Canonical headers must be sorted and lower-cased.
	headers := map[string]string{
		"host":                 req.URL.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, name := range names {
		fmt.Fprintf(&canonicalHeaders, "%s:%s\n", name, strings.TrimSpace(headers[name]))
	}
	signedHeaders := strings.Join(names, ";")

	canonicalRequest := strings.Join([]string{
		req.Method,
		req.URL.EscapedPath(),
		req.URL.RawQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := shortDate + "/" + cfg.Region + "/s3/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hexSHA256([]byte(canonicalRequest)),
	}, "\n")

	signingKey := hmacSHA256([]byte("AWS4"+cfg.SecretKey), shortDate)
	signingKey = hmacSHA256(signingKey, cfg.Region)
	signingKey = hmacSHA256(signingKey, "s3")
	signingKey = hmacSHA256(signingKey, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		cfg.AccessKey, scope, signedHeaders, signature))
}

func hmacSHA256(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

func hexSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// EnsureBucket creates the bucket when missing. It is safe to call repeatedly.
func (s *S3Store) EnsureBucket() error {
	u := *s.base
	u.Path = "/" + s.cfg.Bucket
	u.Host = s.base.Host
	if !s.cfg.PathStyle {
		u.Host = s.cfg.Bucket + "." + s.base.Host
		u.Path = "/"
	}
	req, err := http.NewRequest(http.MethodPut, u.String(), strings.NewReader(""))
	if err != nil {
		return err
	}
	signV4(req, []byte(""), s.cfg, time.Now().UTC())
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// 200 created, 409 already exists / owned by you.
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusConflict {
		return nil
	}
	return fmt.Errorf("create bucket %s: status %d", s.cfg.Bucket, resp.StatusCode)
}

// Presigner is implemented by artifact stores that can hand out a time-limited
// direct download URL, letting the API redirect instead of proxying bytes (P46.0).
type Presigner interface {
	// PresignGet returns a URL that serves the artifact for ttl.
	PresignGet(jobID string, ttl time.Duration) (string, error)
}

// PresignGet builds a SigV4 query-string signed GET URL for the artifact.
func (s *S3Store) PresignGet(jobID string, ttl time.Duration) (string, error) {
	key, err := s.objectKey(jobID)
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if ttl > 7*24*time.Hour {
		ttl = 7 * 24 * time.Hour // SigV4 maximum
	}
	u := s.objectURL(key)
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	shortDate := now.Format("20060102")
	scope := shortDate + "/" + s.cfg.Region + "/s3/aws4_request"

	query := u.Query()
	query.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	query.Set("X-Amz-Credential", s.cfg.AccessKey+"/"+scope)
	query.Set("X-Amz-Date", amzDate)
	query.Set("X-Amz-Expires", strconv.FormatInt(int64(ttl.Seconds()), 10))
	query.Set("X-Amz-SignedHeaders", "host")
	// Canonical query string must be sorted by key (url.Values.Encode does this).
	canonicalQuery := query.Encode()

	canonicalRequest := strings.Join([]string{
		http.MethodGet,
		u.EscapedPath(),
		canonicalQuery,
		"host:" + u.Host + "\n",
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hexSHA256([]byte(canonicalRequest)),
	}, "\n")

	signingKey := hmacSHA256([]byte("AWS4"+s.cfg.SecretKey), shortDate)
	signingKey = hmacSHA256(signingKey, s.cfg.Region)
	signingKey = hmacSHA256(signingKey, "s3")
	signingKey = hmacSHA256(signingKey, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	query.Set("X-Amz-Signature", signature)
	u.RawQuery = query.Encode()
	return u.String(), nil
}
