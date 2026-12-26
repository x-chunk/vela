package r2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"go.xchunk.org/vela/internal/blobtest"
	"go.xchunk.org/vela/internal/config"
	"go.xchunk.org/vela/internal/content"
	"go.xchunk.org/vela/internal/ids"
)

func testConfig(endpoint, bucket string) config.R2Config {
	return config.R2Config{AccountID: "test", Endpoint: endpoint, Bucket: bucket, Prefix: "blobs/", AccessKeyID: "vela-test", SecretAccessKey: "vela-test-secret", Delivery: "proxy", PresignTTL: 5 * time.Minute, PartSize: 8 << 20, UploadConcurrency: 2, PathStyle: true}
}

func TestS3Contract(t *testing.T) {
	endpoint := os.Getenv("VELA_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set VELA_TEST_S3_ENDPOINT to run the shared contract against MinIO")
	}
	newStore := func(t *testing.T) *Store {
		cfg := testConfig(endpoint, "vela-"+ids.NewULID(nil).New())
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.client.CreateBucket(context.Background(), &s3.CreateBucketInput{Bucket: aws.String(cfg.Bucket)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			pending, err := s.client.ListMultipartUploads(context.Background(), &s3.ListMultipartUploadsInput{Bucket: aws.String(cfg.Bucket), Prefix: aws.String(cfg.Prefix)})
			if err != nil {
				t.Error("check pending multipart uploads failed")
			} else if len(pending.Uploads) != 0 {
				t.Errorf("%d multipart uploads remain after the contract", len(pending.Uploads))
			}
			_ = s.Walk(context.Background(), func(i content.BlobInfo) error { return s.Delete(context.Background(), i.ID) })
			_, _ = s.client.DeleteBucket(context.Background(), &s3.DeleteBucketInput{Bucket: aws.String(cfg.Bucket)})
		})
		return s
	}
	blobtest.Run(t, func(t *testing.T) content.Store { return newStore(t) })
	t.Run("parts", func(t *testing.T) {
		// MinIO lists incomplete uploads only for a complete object key, not
		// for a prefix as S3 and R2 do. TestMultipartJanitor* cover cleanup.
		blobtest.RunParts(t, false, func(t *testing.T) blobtest.PartsStore { return newStore(t) })
	})
}

func TestPresignPolicy(t *testing.T) {
	cfg := testConfig("https://example.r2.cloudflarestorage.com", "vela-test")
	cfg.Delivery = "redirect"
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	id := ids.NewULID(nil).New()
	raw, err := s.ContentURL(context.Background(), id, "text/plain", "attachment; filename*=UTF-8''report.txt", "private, no-store", 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query(); q.Get("X-Amz-Expires") != "30" || q.Get("response-content-type") != "text/plain" || q.Get("response-content-disposition") == "" || q.Get("response-cache-control") != "private, no-store" {
		t.Fatalf("presign response policy missing")
	}
	raw, err = s.ContentURL(context.Background(), id, "text/plain", "inline", "public", time.Millisecond)
	if raw != "" || err != nil {
		t.Fatal("near-expiry grant must use proxy")
	}
}

func TestS3SigningRegion(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"", "auto", "us-east-1"} {
		cfg := testConfig("https://s3.example.com", "test")
		cfg.AccountID = ""
		cfg.Region = region
		cfg.Delivery = "redirect"
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := s.ContentURL(context.Background(), ids.NewULID(nil).New(), "text/plain", "inline", "private, no-store", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		want := region
		if want == "" {
			want = "auto"
		}
		if !strings.Contains(u.Query().Get("X-Amz-Credential"), "/"+want+"/s3/aws4_request") {
			t.Fatalf("presign did not use signing region %q", want)
		}
	}
}

func TestErrorsRedactURLs(t *testing.T) {
	err := safeError("upload", fmt.Errorf("request https://secret@example.com/?X-Amz-Signature=secret failed"))
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "https") {
		t.Fatal(err)
	}
}

func TestCheckCaches(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(200) }))
	defer ts.Close()
	s, err := New(testConfig(ts.URL, "test"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("HeadBucket calls=%d", calls)
	}
}

// Cancellation after multipart creation must abort with a usable context.
func TestCanceledMultipartAborts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	aborted := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Query().Has("uploads"):
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>test</Bucket><Key>blob</Key><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == "PUT":
			cancel()
			w.WriteHeader(503)
		case r.Method == "DELETE" && r.URL.Query().Get("uploadId") != "":
			aborted = true
			w.WriteHeader(204)
		case r.Method == "HEAD":
			w.WriteHeader(404)
		case r.Method == "DELETE":
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected request %s", r.Method)
			w.WriteHeader(500)
		}
	}))
	defer ts.Close()
	s, err := New(testConfig(ts.URL, "test"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Put(ctx, ids.NewULID(nil).New(), strings.NewReader(strings.Repeat("x", 9<<20)), content.PutOptions{MaxSize: 10 << 20, SizeHint: -1})
	if err == nil || !aborted {
		t.Fatalf("error=%v abort=%v", err, aborted)
	}
}

func TestOpenCancellationClosesRemoteRequest(t *testing.T) {
	stopped := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = io.WriteString(w, "first bytes")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(stopped)
	}))
	defer ts.Close()
	s, err := New(testConfig(ts.URL, "test"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	body, err := s.Open(ctx, ids.NewULID(nil).New(), 0, -1)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(body, b); err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = body.Close()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("remote request did not stop")
	}
}

func TestMultipartJanitorPagination(t *testing.T) {
	id := ids.NewULID(nil).New()
	key := "blobs/" + id[22:24] + "/" + id[24:] + "/" + id
	pages, aborts := 0, 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			aborts++
			w.WriteHeader(204)
			return
		}
		pages++
		w.Header().Set("Content-Type", "application/xml")
		if pages == 1 {
			_, _ = fmt.Fprintf(w, `<ListMultipartUploadsResult><IsTruncated>true</IsTruncated><NextKeyMarker>%s</NextKeyMarker><NextUploadIdMarker>u1</NextUploadIdMarker><Upload><Key>%s</Key><UploadId>u1</UploadId><Initiated>2020-01-01T00:00:00Z</Initiated></Upload></ListMultipartUploadsResult>`, key, key)
		} else {
			if r.URL.Query().Get("key-marker") != key || r.URL.Query().Get("upload-id-marker") != "u1" {
				t.Error("multipart marker not forwarded")
			}
			_, _ = fmt.Fprintf(w, `<ListMultipartUploadsResult><IsTruncated>false</IsTruncated><Upload><Key>%s</Key><UploadId>u2</UploadId><Initiated>2099-01-01T00:00:00Z</Initiated></Upload><Upload><Key>blobs/foreign</Key><UploadId>foreign</UploadId><Initiated>2020-01-01T00:00:00Z</Initiated></Upload></ListMultipartUploadsResult>`, key)
		}
	}))
	defer ts.Close()
	s, err := New(testConfig(ts.URL, "test"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.CleanParts(context.Background(), time.Now().Add(-24*time.Hour), func(string) bool { return false })
	if err != nil || n != 1 || pages != 2 || aborts != 1 {
		t.Fatalf("janitor: %d %v pages=%d aborts=%d", n, err, pages, aborts)
	}
}

// TestMultipartJanitorKeepsLiveSessions: a resumable upload may be older than
// the age at which abandoned multipart uploads are aborted.
func TestMultipartJanitorKeepsLiveSessions(t *testing.T) {
	live, dead := ids.NewULID(nil).New(), ids.NewULID(nil).New()
	var aborted []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			aborted = append(aborted, r.URL.Query().Get("uploadId"))
			w.WriteHeader(204)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<ListMultipartUploadsResult><IsTruncated>false</IsTruncated>`)
		for _, id := range []string{live, dead} {
			_, _ = fmt.Fprintf(w, `<Upload><Key>blobs/%s/%s/%s</Key><UploadId>%s</UploadId><Initiated>2020-01-01T00:00:00Z</Initiated></Upload>`, id[22:24], id[24:], id, id)
		}
		_, _ = io.WriteString(w, `</ListMultipartUploadsResult>`)
	}))
	defer ts.Close()
	s, err := New(testConfig(ts.URL, "test"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.CleanParts(context.Background(), time.Now().Add(-24*time.Hour), func(id string) bool { return id == live })
	if err != nil || n != 1 || len(aborted) != 1 || aborted[0] != dead {
		t.Fatalf("aborted %v (%d), %v; want only %s", aborted, n, err, dead)
	}
}

func TestOversizedMultipartRejectedBeforeReading(t *testing.T) {
	var requests atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("ETag", `"small"`)
		w.WriteHeader(200)
	}))
	defer ts.Close()
	cfg := testConfig(ts.URL, "test")
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	limit := cfg.PartSize * config.R2MaxUploadParts
	for _, hint := range []int64{-1, limit + 1} {
		var read atomic.Int64
		reader := &countedSource{remaining: 1, read: &read, progress: make(chan struct{}, 1)}
		_, err := s.Put(context.Background(), ids.NewULID(nil).New(), reader, content.PutOptions{MaxSize: limit + 1, SizeHint: hint})
		if !errors.Is(err, content.ErrTooLarge) || read.Load() != 0 || requests.Load() != 0 {
			t.Fatalf("error=%v read=%d requests=%d", err, read.Load(), requests.Load())
		}
	}
	// The exact capacity is accepted without allocating or sending that size.
	_, err = s.Put(context.Background(), ids.NewULID(nil).New(), strings.NewReader("x"), content.PutOptions{MaxSize: limit, SizeHint: 1})
	if err != nil || requests.Load() != 1 {
		t.Fatalf("exact capacity error=%v requests=%d", err, requests.Load())
	}
}
