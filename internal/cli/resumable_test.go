package cli

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/testutil"
)

func resumableHarness(t *testing.T, adjust ...func(*service.Options)) (*harness, *[]string) {
	h := newHarness(t, testutil.WithServiceOptions(func(o *service.Options) {
		o.UploadPartSize = 100
		for _, f := range adjust {
			f(o)
		}
	}))
	h.resumeFrom = 300
	var writes []string
	var mu sync.Mutex // files upload in parallel
	h.onRequest = func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			writes = append(writes, r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		}
	}
	return h, &writes
}

func TestPutContinuesAnInterruptedUpload(t *testing.T) {
	t.Parallel()
	h, writes := resumableHarness(t)
	data := strings.Repeat("0123456789", 45) // 5 parts
	f := h.file("big.txt", data)
	put := []string{"put", f, "docs/big.txt", "--tag", "x", "--expires", "7d"}

	h.fail = func(r *http.Request) error {
		if strings.HasSuffix(r.URL.Path, "/parts/3") {
			return errors.New("network down")
		}
		return nil
	}
	r := h.exec("", put...)
	if r.code != exitNetwork || !strings.Contains(r.stderr, "run the same command again to continue") {
		t.Fatalf("interrupted put = %+v", r)
	}
	if r := h.exec("", "stat", "docs/big.txt"); r.code != exitNotFound {
		t.Fatalf("the file is visible: %+v", r)
	}
	var l api.UploadList
	h.ok("uploads", "ls", "--json").json(t, &l)
	if len(l.Uploads) != 1 || l.Uploads[0].ReceivedParts != 2 {
		t.Fatalf("uploads = %+v", l)
	}
	if r := h.ok("uploads", "ls", "docs/big.txt"); !strings.Contains(r.stdout, l.Uploads[0].ID) {
		t.Errorf("uploads ls = %s", r.stdout)
	}

	// Another file, or other metadata, is another upload.
	h.fail = nil
	h.ok(append(put[:3:3], "--tag", "y")...)
	h.ok("rm", "docs/big.txt")

	*writes = nil
	if r := h.ok(put...); !strings.Contains(r.stderr, "continuing an interrupted upload") {
		t.Errorf("second put = %+v", r)
	}
	if got := strings.Join(*writes, ","); got != "PUT 3,PUT 4,PUT 5,POST complete" {
		t.Errorf("requests = %s", got)
	}
	if got := h.ok("cat", "docs/big.txt").stdout; got != data {
		t.Error("content differs")
	}
	var o api.Object
	h.ok("stat", "docs/big.txt", "--json").json(t, &o)
	if len(o.Tags) != 1 || o.Tags[0] != "x" || o.ExpiresAt == nil {
		t.Errorf("object = %+v", o)
	}
	// Running it once more is a new upload, which must not overwrite.
	if r := h.exec("", put...); r.code != exitConflict || !strings.Contains(r.stderr, "--force") {
		t.Errorf("third put = %+v", r)
	}
	if r := h.ok("uploads", "ls"); r.stdout != "" {
		t.Errorf("left over = %+v", r)
	}
}

func TestPutOutlastsShortOutages(t *testing.T) {
	t.Parallel()
	h, _ := resumableHarness(t)
	data := strings.Repeat("0123456789", 45)
	f := h.file("big.txt", data)
	failures := 0
	h.fail = func(r *http.Request) error {
		// More failures in a row than one request is retried.
		if strings.HasSuffix(r.URL.Path, "/parts/3") && failures < 7 {
			failures++
			return errors.New("network down")
		}
		return nil
	}
	h.ok("put", f)
	if got := h.ok("cat", "big.txt").stdout; got != data || failures != 7 {
		t.Errorf("content differs after %d failures", failures)
	}
}

func TestPutChoosesTheTransport(t *testing.T) {
	t.Parallel()
	h, writes := resumableHarness(t, func(o *service.Options) { o.MaxUploadSessions = 1 })
	small, big := h.file("small.txt", strings.Repeat("s", 299)), h.file("big.txt", strings.Repeat("b", 300))
	h.ok("put", small)
	if got := strings.Join(*writes, ","); got != "PUT small.txt" {
		t.Errorf("small file: %s", got)
	}
	*writes = nil
	h.exec(strings.Repeat("p", 1000), "put", "-", "stdin.txt")
	if got := strings.Join(*writes, ","); got != "PUT stdin.txt" {
		t.Errorf("stdin: %s", got)
	}
	*writes = nil
	h.ok("put", big)
	if got := strings.Join(*writes, ","); got != "POST uploads,PUT 1,PUT 2,PUT 3,POST complete" {
		t.Errorf("big file: %s", got)
	}

	// A server that is full of sessions still takes the file in one request.
	h.fail = func(r *http.Request) error {
		if strings.Contains(r.URL.Path, "/parts/") {
			return errors.New("network down")
		}
		return nil
	}
	h.exec("", "put", big, "stuck.txt")
	*writes = nil
	if r := h.ok("put", big, "other.txt"); !strings.Contains(r.stderr, "in one request") {
		t.Errorf("put to a busy server = %+v", r)
	}
	var l api.UploadList
	h.ok("uploads", "ls", "--json").json(t, &l)
	h.ok("uploads", "rm", l.Uploads[0].ID)
	if r := h.exec("", "uploads", "rm", l.Uploads[0].ID); r.code != exitNotFound {
		t.Errorf("rm of a discarded upload = %+v", r)
	}

	// An old server gets a plain upload without a complaint.
	h.fail = nil
	legacyServer(t, h)
	*writes = nil
	h.ok("put", big, "legacy.txt")
	if got := strings.Join(*writes, ","); got != "PUT legacy.txt" {
		t.Errorf("old server: %s", got)
	}
	h.unsupported("resumable uploads", "uploads", "ls")
}

func TestPutManyResumable(t *testing.T) {
	t.Parallel()
	h, _ := resumableHarness(t)
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		h.file("tree/"+n+".txt", strings.Repeat(n, 450))
	}
	h.ok("put", "-r", h.dir+"/tree", "tree/")
	for _, n := range []string{"a", "f"} {
		if got := h.ok("cat", "tree/"+n+".txt").stdout; got != strings.Repeat(n, 450) {
			t.Errorf("%s differs", n)
		}
	}
}
