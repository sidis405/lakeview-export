package export

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sidis405/lakeview-export/internal/lakeview"
)

const (
	// A URL that storage still refuses after two fresh signatures is not an expiry.
	maxRefetchesPerObject = 2
	// Network drops and storage 5xx: retried from where the file stopped.
	maxRetriesPerObject = 3
)

// A download that receives nothing for this long is dropped and retried from where it stopped,
// for a connection left half-open after the laptop slept or changed network.
var idleTimeout = time.Minute

// No overall timeout: one original can take hours. The context cancels it.
var storage = &http.Client{}

// A single-part upload's ETag is the MD5 of the file. A multipart one has a "-<parts>" suffix
// and is no checksum, so it is not compared.
var md5ETag = regexp.MustCompile(`^[0-9a-f]{32}$`)

// urlSource hands out the manifest's signed URLs and re-reads the export when they expire.
// The generation stops several downloads that hit the same expiry from each re-reading it.
type urlSource struct {
	client *lakeview.Client
	id     string

	mu   sync.Mutex
	gen  int
	urls map[string]string
}

func newURLSource(client *lakeview.Client, exp lakeview.Export) *urlSource {
	s := &urlSource{client: client, id: exp.ID}
	s.set(exp.Manifest)
	return s
}

func (s *urlSource) set(m *lakeview.Manifest) {
	s.urls = make(map[string]string, len(m.Objects))
	for _, obj := range m.Objects {
		s.urls[obj.Key] = obj.URL
	}
}

func (s *urlSource) get(key string) (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.urls[key], s.gen
}

func (s *urlSource) refresh(ctx context.Context, seen int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seen != s.gen {
		return nil
	}
	exp, err := s.client.GetExport(ctx, s.id)
	if err != nil {
		return fmt.Errorf("re-reading the export for fresh URLs: %w", err)
	}
	if exp.Manifest == nil {
		return fmt.Errorf("export %s is %s and has no manifest any more", s.id, exp.Status)
	}
	s.set(exp.Manifest)
	s.gen++
	return nil
}

// downloadObject reports false when the file was already downloaded by an earlier run.
func downloadObject(ctx context.Context, o Options, urls *urlSource, sums *sumsFile, obj lakeview.Object) (bool, error) {
	rel := "files/" + obj.Key
	path, err := localPath(o.Dir, "files", obj.Key)
	if err != nil {
		return false, err
	}
	if sums.has(rel) {
		if _, err := os.Stat(path); err == nil {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}

	part := path + ".part"
	var etag string
	for refetches, retries := 0, 0; ; {
		signed, gen := urls.get(obj.Key)
		if signed == "" {
			return false, fmt.Errorf("%s is no longer in the export", obj.Key)
		}
		before := fileSize(part)
		etag, err = fetchInto(ctx, signed, part)
		if err == nil {
			break
		}
		// The caps are for a file that makes no progress. A long download that keeps moving may
		// drop and outlive its URL many times.
		if fileSize(part) > before {
			refetches, retries = 0, 0
		}
		switch {
		case errors.Is(err, errExpired) && refetches < maxRefetchesPerObject:
			refetches++
			if err := urls.refresh(ctx, gen); err != nil {
				return false, err
			}
		case isTransient(err) && retries < maxRetriesPerObject && ctx.Err() == nil:
			retries++
			if err := sleepWith(ctx, o.Sleep, time.Duration(retries)*2*time.Second); err != nil {
				return false, err
			}
		default:
			return false, fmt.Errorf("%s: %w", obj.Key, err)
		}
	}

	sha, sum, err := hashFile(part)
	if err != nil {
		return false, err
	}
	if md5ETag.MatchString(etag) && etag != sum {
		_ = os.Remove(part)
		return false, fmt.Errorf("%s: checksum differs from the one storage holds; the file was removed, run again to fetch it anew", obj.Key)
	}
	if err := os.Rename(part, path); err != nil {
		return false, err
	}
	return true, sums.add(rel, sha)
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

type transientError struct{ err error }

func (e transientError) Error() string { return e.err.Error() }
func (e transientError) Unwrap() error { return e.err }

func isTransient(err error) bool {
	var t transientError
	return errors.As(err, &t)
}

// fetchInto downloads signed into part, going on from part's current size. It returns the
// object's ETag, without quotes.
func fetchInto(ctx context.Context, signed, part string) (string, error) {
	offset := fileSize(part)

	// The timer cancels the request when nothing arrives for idleTimeout; every read resets it.
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(idleTimeout, cancel)
	defer idle.Stop()
	quiet := func(err error) error {
		if ctx.Err() == nil && reqCtx.Err() != nil {
			return transientError{fmt.Errorf("storage sent nothing for %s", idleTimeout)}
		}
		return transientError{withoutURL(err)}
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, signed, nil)
	if err != nil {
		return "", errors.New("the export holds a URL that can't be read")
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := storage.Do(req)
	if err != nil {
		return "", quiet(err)
	}
	defer resp.Body.Close()
	etag := strings.Trim(resp.Header.Get("ETag"), `"`)

	flags := os.O_CREATE | os.O_WRONLY
	switch {
	case resp.StatusCode == http.StatusOK:
		flags |= os.O_TRUNC
		offset = 0
	case resp.StatusCode == http.StatusPartialContent:
		flags |= os.O_APPEND
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0:
		// An earlier run wrote the whole file but stopped before renaming it. A part file of
		// another size is left from something else and is downloaded again.
		if rangeTotal(resp.Header.Get("Content-Range")) == offset {
			return etag, nil
		}
		if err := os.Remove(part); err != nil {
			return "", err
		}
		return "", transientError{errors.New("the partial file did not match the object; starting it again")}
	case resp.StatusCode == http.StatusForbidden:
		return "", errExpired
	case resp.StatusCode >= 500:
		return "", transientError{fmt.Errorf("storage answered %d", resp.StatusCode)}
	default:
		return "", fmt.Errorf("storage answered %d", resp.StatusCode)
	}

	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", err
	}
	written, copyErr := io.Copy(f, readerFunc(func(p []byte) (int, error) {
		idle.Reset(idleTimeout)
		return resp.Body.Read(p)
	}))
	if err := f.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	if copyErr != nil {
		return "", quiet(copyErr)
	}
	if total := rangeTotal(resp.Header.Get("Content-Range")); total >= 0 && offset+written != total {
		return "", transientError{fmt.Errorf("got %d of %d bytes", offset+written, total)}
	}
	return etag, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// rangeTotal reads the total size from "bytes 10-99/100", or -1.
func rangeTotal(header string) int64 {
	_, total, ok := strings.Cut(header, "/")
	if !ok {
		return -1
	}
	n, err := strconv.ParseInt(total, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// withoutURL drops the request URL from a transport error: a signed URL in an error message
// would hand out the file to anyone who reads the log.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func hashFile(path string) (sha, sum string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	s, m := sha256.New(), md5.New()
	if _, err := io.Copy(io.MultiWriter(s, m), f); err != nil {
		return "", "", err
	}
	return hex.EncodeToString(s.Sum(nil)), hex.EncodeToString(m.Sum(nil)), nil
}
