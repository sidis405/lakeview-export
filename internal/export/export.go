// Package export downloads a whole Lakeview library into a folder and can check it later.
//
// The folder holds:
//
//	files/<object key>    every file in the export, under the key Lakeview stores it at
//	metadata/<id>.json    each Video as GET /v1/videos/{id} returns it
//	export.json           the export's manifest without its signed URLs: which file is which
//	SHA256SUMS            one line per finished file, in the format `sha256sum -c` reads
//	.lakeview-export.json the export id, so running again resumes the same export
package export

import (
	"context"
	"encoding/json"
	"errors"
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
	New   bool
	Log   io.Writer
	Sleep func(context.Context, time.Duration) error
}

type Summary struct{ Downloaded, Skipped int }

func Run(ctx context.Context, o Options) (Summary, error) {
	if o.Parallel < 1 {
		o.Parallel = 1
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	if err := os.MkdirAll(o.Dir, 0o755); err != nil {
		return Summary{}, err
	}

	exp, err := startOrResume(ctx, o)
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
	if err := writeMetadata(ctx, o, m.Videos); err != nil {
		return summary, err
	}
	fmt.Fprintf(o.Log, "done: %d downloaded, %d already there, %d videos\n", summary.Downloaded, summary.Skipped, len(m.Videos))
	return summary, nil
}

func startOrResume(ctx context.Context, o Options) (lakeview.Export, error) {
	if !o.New {
		if id := savedExportID(o.Dir); id != "" {
			exp, err := o.Client.GetExport(ctx, id)
			if err == nil {
				fmt.Fprintf(o.Log, "resuming export %s\n", id)
				return exp, nil
			}
			if !lakeview.IsStatus(err, 404) {
				return lakeview.Export{}, err
			}
			fmt.Fprintf(o.Log, "export %s is gone; starting a new one\n", id)
		}
	}
	exp, err := o.Client.CreateExport(ctx, o.Tiers)
	if err != nil {
		return lakeview.Export{}, fmt.Errorf("starting the export: %w", err)
	}
	fmt.Fprintf(o.Log, "started export %s\n", exp.ID)
	state, _ := json.Marshal(map[string]string{"export_id": exp.ID})
	return exp, os.WriteFile(filepath.Join(o.Dir, stateFile), state, 0o600)
}

func savedExportID(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		return ""
	}
	var state struct {
		ExportID string `json:"export_id"`
	}
	_ = json.Unmarshal(raw, &state)
	return state.ExportID
}

func waitUntilBuilt(ctx context.Context, o Options, exp lakeview.Export) (lakeview.Export, error) {
	for {
		switch exp.Status {
		case "succeeded":
			return exp, nil
		case "failed", "cancelled":
			return exp, exportFailed(exp)
		}
		wait := exp.PollAfter
		if wait <= 0 {
			wait = defaultPollAfter
		}
		fmt.Fprintf(o.Log, "export %s is %s\n", exp.ID, exp.Status)
		if err := sleepWith(ctx, o.Sleep, wait); err != nil {
			return exp, err
		}
		var err error
		if exp, err = o.Client.GetExport(ctx, exp.ID); err != nil {
			return exp, err
		}
	}
}

func exportFailed(exp lakeview.Export) error {
	switch exp.FailReason {
	case "too_many_objects":
		return fmt.Errorf("export %s failed: too_many_objects, the library holds more files than one export may list; leave out --renditions", exp.ID)
	case "":
		return fmt.Errorf("export %s %s; run again with --new to start another", exp.ID, exp.Status)
	}
	return fmt.Errorf("export %s failed: %s", exp.ID, exp.FailReason)
}

// downloadAll runs o.Parallel downloads at once and stops them all at the first error.
func downloadAll(ctx context.Context, o Options, exp lakeview.Export, sums *sumsFile) (Summary, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	urls := newURLSource(o.Client, exp)
	objects := exp.Manifest.Objects
	jobs := make(chan lakeview.Object)
	var downloaded, skipped, finished atomic.Int64
	var firstErr error
	var errOnce sync.Once
	var logMu sync.Mutex // o.Log need not be safe for concurrent writes
	var wg sync.WaitGroup

	for range o.Parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for obj := range jobs {
				got, err := downloadObject(ctx, o, urls, sums, obj)
				if err != nil {
					errOnce.Do(func() { firstErr = err; cancel() })
					continue
				}
				if got {
					downloaded.Add(1)
				} else {
					skipped.Add(1)
				}
				logMu.Lock()
				fmt.Fprintf(o.Log, "[%d/%d] %s\n", finished.Add(1), len(objects), obj.Key)
				logMu.Unlock()
			}
		}()
	}
	for _, obj := range objects {
		select {
		case jobs <- obj:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()

	summary := Summary{Downloaded: int(downloaded.Load()), Skipped: int(skipped.Load())}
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

func writeMetadata(ctx context.Context, o Options, videos []lakeview.Video) error {
	for _, v := range videos {
		path, _ := localPath(o.Dir, "metadata", v.ID+".json")
		if _, err := os.Stat(path); err == nil {
			continue
		}
		raw, err := o.Client.GetVideo(ctx, v.ID)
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
	if name == "" || strings.Contains(name, `\`) || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("unsafe name %q in the export: it would be written outside %s", name, filepath.Join(dir, sub))
	}
	return filepath.Join(dir, sub, rel), nil
}

func sleepWith(ctx context.Context, sleep func(context.Context, time.Duration) error, d time.Duration) error {
	if sleep != nil {
		return sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

var errExpired = errors.New("the download URL expired")
