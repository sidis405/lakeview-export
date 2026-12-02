package export

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeLakeview serves the three API routes the tool calls and a storage host that answers
// presigned URLs the way R2 does: Range requests, an MD5 ETag, and 403 once a URL is stale.
type fakeLakeview struct {
	t      *testing.T
	server *httptest.Server

	mu         sync.Mutex
	files      map[string][]byte // object key -> content
	keys       []string          // manifest order
	videos     []string
	statuses   []string // statuses returned by successive polls; the last one repeats
	failReason string
	generation int // bumped on every manifest read; a URL of an older generation gets 403
	expireOnce bool
	badETag    string
	known      map[string]bool // export ids GET answers; a create adds one
	failedIDs  map[string]bool // exports that answer failed whatever statuses says
	titleTail  string          // appended to every Video title, to show a library that changed
	stallOnce  bool            // the first storage GET sends half the file, then goes quiet
	dropsLeft  int             // storage GETs that send 3 bytes and then cut the connection
	goneVideos map[string]bool // Videos that answer 404, deleted after the export was built
	// ignoreRangeStart answers a Range request with the whole file as a 206, as a broken proxy would
	ignoreRangeStart bool

	creates      int
	createBodies []string
	idemKeys     []string
	polls        int
	storageGets  int
	ranges       []string
	authHeaders  []string
}

func newFakeLakeview(t *testing.T) *fakeLakeview {
	f := &fakeLakeview{
		t:         t,
		files:     map[string][]byte{},
		statuses:  []string{"succeeded"},
		known:     map[string]bool{"exp_1": true},
		failedIDs: map[string]bool{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeLakeview) addObject(videoID, key, content string) {
	f.files[key] = []byte(content)
	f.keys = append(f.keys, key)
	for _, v := range f.videos {
		if v == videoID {
			return
		}
	}
	f.videos = append(f.videos, videoID)
}

func (f *fakeLakeview) apiURL() string { return f.server.URL + "/api" }

func (f *fakeLakeview) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if strings.HasPrefix(r.URL.Path, "/storage/") {
		f.serveStorage(w, r)
		return
	}

	f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))
	w.Header().Set("Content-Type", "application/vnd.api+json")

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/exports":
		f.creates++
		body, _ := io.ReadAll(r.Body)
		f.createBodies = append(f.createBodies, string(body))
		f.idemKeys = append(f.idemKeys, r.Header.Get("Idempotency-Key"))
		id := fmt.Sprintf("exp_%d", f.creates)
		f.known[id] = true
		w.WriteHeader(http.StatusAccepted)
		f.writeExport(w, id, "queued")
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/exports/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/exports/")
		if !f.known[id] {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errors":[{"status":"404","title":"Not Found","detail":"No such export."}]}`))
			return
		}
		status := f.statuses[min(f.polls, len(f.statuses)-1)]
		f.polls++
		if f.failedIDs[id] {
			status = "failed"
		}
		f.writeExport(w, id, status)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/videos/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/videos/")
		if f.goneVideos[id] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"type":"videos","id":%q,"attributes":{"title":"Title %s%s"}}}`, id, id, f.titleTail)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeLakeview) writeExport(w http.ResponseWriter, id, status string) {
	meta := map[string]any{"poll_after_seconds": 0, "manifest": nil}
	attrs := map[string]any{"type": "export", "status": status, "error": nil}
	if status == "failed" {
		attrs["error"] = map[string]any{"class": "rejected", "reason": f.failReason}
	}
	if status == "succeeded" {
		f.generation++
		var objects []map[string]any
		for _, key := range f.keys {
			videoID := strings.SplitN(key, "/", 2)[0]
			objects = append(objects, map[string]any{
				"video_id": videoID, "kind": "source", "type": nil, "language": nil, "key": key,
				"url": fmt.Sprintf("%s/storage/%d/%s?X-Amz-Signature=secret", f.server.URL, f.generation, key),
			})
		}
		var videos []map[string]any
		for _, v := range f.videos {
			videos = append(videos, map[string]any{"id": v, "title": "Title " + v, "description": nil})
		}
		meta["poll_after_seconds"] = nil
		meta["manifest"] = map[string]any{
			"export":  map[string]any{"scope": "library", "tiers": []string{"assets"}, "expires_in_seconds": 3600},
			"counts":  map[string]any{"videos": len(f.videos), "objects": len(f.keys)},
			"videos":  videos,
			"objects": objects,
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"type": "exports", "id": id, "attributes": attrs},
		"meta": meta,
	})
}

func (f *fakeLakeview) serveStorage(w http.ResponseWriter, r *http.Request) {
	f.storageGets++
	rest := strings.TrimPrefix(r.URL.Path, "/storage/")
	genStr, key, _ := strings.Cut(rest, "/")
	gen, _ := strconv.Atoi(genStr)
	if f.expireOnce && gen == 1 {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<Error><Code>AccessDenied</Code><Message>Request has expired</Message></Error>"))
		return
	}
	content, ok := f.files[key]
	if !ok || f.goneVideos[strings.SplitN(key, "/", 2)[0]] {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	sum := md5.Sum(content)
	etag := hex.EncodeToString(sum[:])
	if f.badETag != "" {
		etag = f.badETag
	}
	w.Header().Set("ETag", `"`+etag+`"`)

	rangeHeader := r.Header.Get("Range")
	f.ranges = append(f.ranges, rangeHeader)
	if f.stallOnce {
		f.stallOnce = false
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write(content[:len(content)/2])
		w.(http.Flusher).Flush()
		f.mu.Unlock()
		<-r.Context().Done()
		f.mu.Lock()
		return
	}
	start := 0
	if rangeHeader != "" {
		start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rangeHeader, "bytes="), "-"))
	}
	if f.dropsLeft > 0 && start < len(content) {
		f.dropsLeft--
		end := min(start+3, len(content))
		w.Header().Set("Content-Length", strconv.Itoa(len(content)-start))
		if rangeHeader != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(content)-1, len(content)))
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(content[start:end])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
	if f.ignoreRangeStart && rangeHeader != "" {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(content)-1, len(content)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(content)
		return
	}
	if rangeHeader == "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write(content)
		return
	}
	if start >= len(content) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(content)))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(content)-1, len(content)))
	w.Header().Set("Content-Length", strconv.Itoa(len(content)-start))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(content[start:])
}
