package export

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const sumsName = "SHA256SUMS"

// sumsFile is SHA256SUMS: a line is added as each file finishes, so a run that stops halfway
// keeps the checksums of everything it finished, and the next run skips those files.
type sumsFile struct {
	path string

	mu   sync.Mutex
	seen map[string]bool
}

func openSums(dir string) (*sumsFile, error) {
	s := &sumsFile{path: filepath.Join(dir, sumsName), seen: map[string]bool{}}
	lines, err := readSums(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, l := range lines {
		s.seen[l.path] = true
	}
	if os.IsNotExist(err) {
		// An empty library downloads no file, but the folder must still verify as an export.
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *sumsFile) has(rel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[rel]
}

// add lists a finished file. A file listed before, then deleted and fetched again, has its line
// replaced, so verify counts it once.
func (s *sumsFile) add(rel, sha string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[rel] {
		return s.replace(rel, sha)
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(f, "%s  %s\n", sha, rel); err != nil {
		f.Close()
		return err
	}
	s.seen[rel] = true
	return f.Close()
}

func (s *sumsFile) replace(rel, sha string) error {
	lines, err := readSums(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, l := range lines {
		if l.path == rel {
			l.sha = sha
		}
		fmt.Fprintf(&b, "%s  %s\n", l.sha, l.path)
	}
	return writeAtomically(s.path, []byte(b.String()))
}

type sumLine struct{ sha, path string }

func readSums(dir string) ([]sumLine, error) {
	f, err := os.Open(filepath.Join(dir, sumsName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []sumLine
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		sha, path, ok := strings.Cut(scanner.Text(), "  ")
		if ok {
			lines = append(lines, sumLine{sha: sha, path: path})
		}
	}
	return lines, scanner.Err()
}

// Report is what Verify found: how many files SHA256SUMS lists, and one line per file that
// is missing or no longer matches.
type Report struct {
	Checked  int
	Problems []string
}

// Verify hashes every file SHA256SUMS lists again, for a copy moved to another disk or kept
// for years.
func Verify(dir string) (Report, error) {
	lines, err := readSums(dir)
	if err != nil {
		return Report{}, fmt.Errorf("%s is not an export folder: %w", dir, err)
	}
	var r Report
	for _, l := range lines {
		r.Checked++
		path, err := localPath(dir, "", l.path)
		if err != nil {
			r.Problems = append(r.Problems, l.path+": "+err.Error())
			continue
		}
		sha, _, err := hashFile(path)
		switch {
		case os.IsNotExist(err):
			r.Problems = append(r.Problems, l.path+": missing")
		case err != nil:
			r.Problems = append(r.Problems, l.path+": "+err.Error())
		case sha != l.sha:
			r.Problems = append(r.Problems, l.path+": checksum differs")
		}
	}
	return r, nil
}
