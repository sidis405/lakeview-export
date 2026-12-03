// Package export downloads a whole Lakeview library into a folder and can check it later.
//
// The folder holds:
//
//	files/<object key>    every file in the export, under the key Lakeview stores it at
//	metadata/<id>.json    each Video as GET /v1/videos/{id} returns it
//	export.json           the export's manifest without its signed URLs: which file is which
//	SHA256SUMS            one line per finished file, in the format `sha256sum -c` reads
//	.lakeview-export.json the export id and tiers, so running again resumes the same export
package export

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sidis405/lakeview-export/internal/lakeview"
)

const stateFile = ".lakeview-export.json"

// Lakeview's own poll interval; used when an answer leaves it out.
const defaultPollAfter = 3 * time.Second

type Options struct {
	Client *lakeview.Client
	Dir    string
	// Tiers is sent as the export's `tiers`: "assets" adds generated Assets such as captions,
	// "renditions" adds the encoded Renditions. The Source and uploaded Assets always come.
	Tiers    []string
	Parallel int
	// New ignores a saved export and starts another, for a library that changed since.
	New bool
	Log io.Writer
	// Sleep waits between polls and between retries. Nil means lakeview.Sleep.
	Sleep func(context.Context, time.Duration) error
}

// Summary counts the files a run downloaded, the ones an earlier run had already finished, and
// the ones whose Video was deleted after the export was built.
type Summary struct{ Downloaded, Skipped, Gone int }

// Run starts or resumes an export into o.Dir, waits until Lakeview has built it, and downloads
// every file it lists plus each Video's details. It returns at the first error; running it
// again goes on from there.
func Run(ctx context.Context, o Options) (Summary, error) {
	if o.Parallel < 1 {
		o.Parallel = 1
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.Sleep == nil {
		o.Sleep = lakeview.Sleep
	}
	o.Log = &lockedWriter{w: o.Log} // the download workers all write to it
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return Summary{}, err
	}

	exp, state, err := startOrResume(ctx, o)
	if err != nil {
		return Summary{}, err
	}
	if exp, err = waitUntilBuilt(ctx, o, exp); err != nil {
		return Summary{}, err
	}
	m := exp.Manifest

	// Keys and ids come from the server. Every one is checked before the first byte is written,
	// so a bad one can't leave a half-written export behind.
	for _, obj := range m.Objects {
		if _, err := localPath(o.Dir, "files", obj.Key); err != nil {
			return Summary{}, err
		}
	}
	for _, v := range m.Videos {
		if _, err := localPath(o.Dir, "metadata", v.ID+".json"); err != nil {
			return Summary{}, err
		}
	}
	if err := writeManifest(o.Dir, m); err != nil {
		return Summary{}, err
	}

	sums, err := openSums(o.Dir)
	if err != nil {
		return Summary{}, err
	}
	summary, err := downloadAll(ctx, o, exp, sums)
	if err != nil {
		return summary, err
	}
	if err := writeMetadata(ctx, o, m.Videos, !state.MetadataDone); err != nil {
		return summary, err
	}
	state.MetadataDone = true
	if err := writeState(o.Dir, state); err != nil {
		return summary, err
	}
	fmt.Fprintf(o.Log, "done: %d downloaded, %d already there, %d deleted since the export was built, %d videos\n", summary.Downloaded, summary.Skipped, summary.Gone, len(m.Videos))
	return summary, nil
}

// downloadAll runs o.Parallel downloads at once and stops them all at the first error.
func downloadAll(ctx context.Context, o Options, exp lakeview.Export, sums *sumsFile) (Summary, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	urls := newURLSource(o.Client, exp)
	objects := exp.Manifest.Objects
	jobs := make(chan lakeview.Object)
	var downloaded, skipped, gone, finished atomic.Int64
	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup

	for range o.Parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for obj := range jobs {
				outcome, err := downloadObject(ctx, o, urls, sums, obj)
				if err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					continue
				}
				switch outcome {
				case outcomeDownloaded:
					downloaded.Add(1)
				case outcomeAlreadyThere:
					skipped.Add(1)
				case outcomeGone:
					gone.Add(1)
				}
				fmt.Fprintf(o.Log, "[%d/%d] %s\n", finished.Add(1), len(objects), obj.Key)
			}
		}()
	}
send:
	for _, obj := range objects {
		select {
		case jobs <- obj:
		case <-ctx.Done():
			break send
		}
	}
	close(jobs)
	wg.Wait()

	summary := Summary{Downloaded: int(downloaded.Load()), Skipped: int(skipped.Load()), Gone: int(gone.Load())}
	if firstErr == nil {
		firstErr = ctx.Err()
	}
	return summary, firstErr
}

// writeManifest keeps the manifest without its URLs: they are signed, expire within the
// hour, and would let anyone holding the file download the library until then.
func writeManifest(dir string, m *lakeview.Manifest) error {
	unsigned := *m
	unsigned.Objects = make([]lakeview.Object, len(m.Objects))
	for i, obj := range m.Objects {
		obj.URL = ""
		unsigned.Objects[i] = obj
	}
	raw, err := json.MarshalIndent(unsigned, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "export.json"), append(raw, '\n'), 0o644)
}

// writeMetadata skips a Video whose file is there from an earlier run, unless refresh is set.
// A Video deleted since the export was built is left out; the next export won't list it.
func writeMetadata(ctx context.Context, o Options, videos []lakeview.Video, refresh bool) error {
	for _, v := range videos {
		path, _ := localPath(o.Dir, "metadata", v.ID+".json")
		if _, err := os.Stat(path); err == nil && !refresh {
			continue
		}
		raw, err := o.Client.GetVideo(ctx, v.ID)
		if lakeview.IsStatus(err, 404) {
			fmt.Fprintf(o.Log, "video %s was deleted since the export was built; no details saved\n", v.ID)
			continue
		}
		if err != nil {
			return fmt.Errorf("reading video %s: %w", v.ID, err)
		}
		content := []byte(raw)
		if indented, err := indentJSON(raw); err == nil {
			content = indented
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := writeAtomically(path, append(content, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func indentJSON(raw []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.MarshalIndent(v, "", "  ")
}

func writeAtomically(path string, content []byte) error {
	tmp := path + ".part"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// localPath joins a server-given name under dir/sub and refuses one that would land outside it.
func localPath(dir, sub, name string) (string, error) {
	rel := filepath.FromSlash(name)
	if name == "" || strings.ContainsAny(name, "\\\n\r") || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("unsafe name %q in the export: it would be written outside %s", name, filepath.Join(dir, sub))
	}
	return filepath.Join(dir, sub, rel), nil
}

// lockedWriter lets the parallel download workers share one Log that need not be safe itself.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
