package export

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	errExpired = errors.New("the download URL expired")
	errGone    = errors.New("storage no longer holds the file")
)

// A download that receives nothing for this long is dropped and retried from where it stopped,
// for a connection left half-open after the laptop slept or changed network.
var idleTimeout = time.Minute

// No overall timeout: one original can take hours. The context cancels it.
var storage = &http.Client{}

// fetchInto downloads signed into part, going on from part's current size. It returns the
// object's ETag, without quotes.
func fetchInto(ctx context.Context, signed, part string) (string, error) {
	offset := fileSize(part)

	// The timer cancels the request when nothing arrives for idleTimeout; every read resets it.
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(idleTimeout, cancel)
	defer idle.Stop()
	transient := func(err error) error {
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
		return "", transient(err)
	}
	defer resp.Body.Close()
	etag := strings.Trim(resp.Header.Get("ETag"), `"`)

	flags := os.O_CREATE | os.O_WRONLY
	switch {
	case resp.StatusCode == http.StatusOK:
		flags |= os.O_TRUNC
		offset = 0
	case resp.StatusCode == http.StatusPartialContent:
		// Appending a range that doesn't start where the file stops would corrupt it.
		if rangeStart(resp.Header.Get("Content-Range")) != offset {
			if err := os.Remove(part); err != nil {
				return "", err
			}
			return "", transientError{errors.New("storage sent another range than asked; starting the file again")}
		}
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
	case resp.StatusCode == http.StatusNotFound:
		return "", errGone
	case resp.StatusCode >= 500:
		return "", transientError{fmt.Errorf("storage answered %d", resp.StatusCode)}
	default:
		return "", fmt.Errorf("storage answered %d", resp.StatusCode)
	}

	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", err
	}
	var readErr error
	written, copyErr := io.Copy(f, readerFunc(func(p []byte) (int, error) {
		idle.Reset(idleTimeout)
		n, err := resp.Body.Read(p)
		if err != io.EOF {
			readErr = err
		}
		return n, err
	}))
	if err := f.Close(); err != nil && copyErr == nil {
		copyErr = err
	}
	// Only a failed read is worth retrying; a full disk is not.
	if readErr != nil {
		return "", transient(readErr)
	}
	if copyErr != nil {
		return "", copyErr
	}
	if total := rangeTotal(resp.Header.Get("Content-Range")); total >= 0 && offset+written != total {
		return "", transientError{fmt.Errorf("got %d of %d bytes", offset+written, total)}
	}
	return etag, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// rangeStart reads the first byte from "bytes 10-99/100", or -1.
func rangeStart(header string) int64 {
	spec, ok := strings.CutPrefix(header, "bytes ")
	if !ok {
		return -1
	}
	first, _, _ := strings.Cut(spec, "-")
	n, err := strconv.ParseInt(first, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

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
