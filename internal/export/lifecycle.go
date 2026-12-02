package export

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/sidis405/lakeview-export/internal/lakeview"
)

// The export's life on the Lakeview side: start one or resume the saved one, then wait until
// its file list is built.

type savedState struct {
	ExportID string   `json:"export_id"`
	Tiers    []string `json:"tiers"`
	// MetadataDone is false until a run of this export has written every Video's details. A
	// new export is for a library that may have changed, so its first full run reads them all
	// again, even when an earlier run of it stopped halfway.
	MetadataDone bool `json:"metadata_done"`
}

func writeState(dir string, state savedState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, stateFile), raw, 0o600)
}

// startOrResume goes on with the saved export when it asked for the same tiers and can still
// be downloaded; otherwise it starts a new one. It returns the state to save once done.
func startOrResume(ctx context.Context, o Options) (lakeview.Export, savedState, error) {
	saved := readState(o.Dir)
	switch {
	case o.New || saved.ExportID == "":
	case !sameTiers(saved.Tiers, o.Tiers):
		fmt.Fprintf(o.Log, "export %s asked for other files; starting a new one\n", saved.ExportID)
	default:
		exp, err := o.Client.GetExport(ctx, saved.ExportID)
		switch {
		case lakeview.IsStatus(err, 404):
			fmt.Fprintf(o.Log, "export %s is gone; starting a new one\n", saved.ExportID)
		case err != nil:
			return lakeview.Export{}, saved, err
		case exp.Status == "failed" || exp.Status == "cancelled":
			fmt.Fprintf(o.Log, "export %s %s; starting a new one\n", saved.ExportID, exp.Status)
		default:
			fmt.Fprintf(o.Log, "resuming export %s\n", saved.ExportID)
			return exp, saved, nil
		}
	}

	exp, err := o.Client.CreateExport(ctx, o.Tiers)
	if err != nil {
		return lakeview.Export{}, saved, fmt.Errorf("starting the export: %w", err)
	}
	fmt.Fprintf(o.Log, "started export %s\n", exp.ID)
	state := savedState{ExportID: exp.ID, Tiers: o.Tiers}
	return exp, state, writeState(o.Dir, state)
}

func readState(dir string) savedState {
	var state savedState
	if raw, err := os.ReadFile(filepath.Join(dir, stateFile)); err == nil {
		_ = json.Unmarshal(raw, &state)
	}
	return state
}

func sameTiers(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func waitUntilBuilt(ctx context.Context, o Options, exp lakeview.Export) (lakeview.Export, error) {
	for {
		switch exp.Status {
		case "succeeded":
			if exp.Manifest == nil {
				return exp, fmt.Errorf("export %s has succeeded but lists no files; run again with --new", exp.ID)
			}
			return exp, nil
		case "failed", "cancelled":
			return exp, exportFailed(exp)
		case "queued", "running":
		default:
			return exp, fmt.Errorf("export %s is %s, which this version does not know; run again with --new", exp.ID, exp.Status)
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
		return fmt.Errorf("export %s failed: too_many_objects, the library holds more files than one export may list; run again without --renditions", exp.ID)
	case "":
		return fmt.Errorf("export %s %s; run again to start another", exp.ID, exp.Status)
	}
	return fmt.Errorf("export %s failed: %s", exp.ID, exp.FailReason)
}
