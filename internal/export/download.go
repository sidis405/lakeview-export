package export

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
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

// A single-part upload's ETag is the MD5 of the file. A multipart one has a "-<parts>" suffix
// and is no checksum, so it is not compared.
var md5ETag = regexp.MustCompile(`^[0-9a-f]{32}$`)

// urlSource hands out the manifest's signed URLs and re-reads the export when they expire.
// gen counts the re-reads. When several downloads hit the same expiry, only the first one
// re-reads the export; the others see gen has moved on and use the fresh URLs.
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

type outcome int

const (
	outcomeDownloaded outcome = iota
	outcomeAlreadyThere
	// The Video was deleted after the export was built, so nothing is on disk for it.
	outcomeGone
)

// downloadObject says whether it fetched the file, found an earlier run's copy, or found the Video deleted.
func downloadObject(ctx context.Context, o Options, urls *urlSource, sums *sumsFile, obj lakeview.Object) (outcome, error) {
	rel := "files/" + obj.Key
	path, err := localPath(o.Dir, "files", obj.Key)
	if err != nil {
		return outcomeDownloaded, err
	}
	if sums.has(rel) {
		if _, err := os.Stat(path); err == nil {
			return outcomeAlreadyThere, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return outcomeDownloaded, err
	}

	part := path + ".part"
	var etag string
	for refetches, retries := 0, 0; ; {
		signed, gen := urls.get(obj.Key)
		if signed == "" {
			return outcomeDownloaded, fmt.Errorf("%s is no longer in the export", obj.Key)
		}
		before := fileSize(part)
		etag, err = fetchInto(ctx, signed, part)
		if err == nil {
			break
		}
		if errors.Is(err, errGone) {
			// The Video was deleted after the export was built; the next export won't list it.
			fmt.Fprintf(o.Log, "%s was deleted since the export was built; skipped\n", obj.Key)
			// An earlier interrupted run may have left a partial file, which nothing will ever resume.
			_ = os.Remove(part)
			return outcomeGone, nil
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
				return outcomeDownloaded, err
			}
		case isTransient(err) && retries < maxRetriesPerObject && ctx.Err() == nil:
			retries++
			if err := o.Sleep(ctx, time.Duration(retries)*2*time.Second); err != nil {
				return outcomeDownloaded, err
			}
		default:
			return outcomeDownloaded, fmt.Errorf("%s: %w", obj.Key, err)
		}
	}

	sha, sum, err := hashFile(part)
	if err != nil {
		return outcomeDownloaded, err
	}
	if md5ETag.MatchString(etag) && etag != sum {
		_ = os.Remove(part)
		return outcomeDownloaded, fmt.Errorf("%s: checksum differs from the one storage holds; the file was removed, run again to fetch it anew", obj.Key)
	}
	if err := os.Rename(part, path); err != nil {
		return outcomeDownloaded, err
	}
	return outcomeDownloaded, sums.add(rel, sha)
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
