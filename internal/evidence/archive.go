package evidence

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// archive is an append-only file with one JSON record per line. A record is
// written before it is acknowledged, so records may leave memory without being lost.
type archive struct {
	file   *os.File
	size   int64
	broken error // set when a failed write could not be undone
}

func openArchive(dir, sessionID string) (*archive, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("evidence archive: %w", err)
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, sessionID)
	// Each run has its own file: a chain starts at index 0. CreateTemp adds a random
	// part, so two names that map to one string cannot share a file.
	f, err := os.CreateTemp(dir, fmt.Sprintf("%s-%s-*.ndjson", name, time.Now().UTC().Format("20060102T150405")))
	if err != nil {
		return nil, fmt.Errorf("evidence archive: %w", err)
	}
	return &archive{file: f}, nil
}

func (a *archive) append(line []byte) error {
	if a.broken != nil {
		return a.broken
	}
	n, err := a.file.Write(append(line, '\n'))
	if err == nil {
		a.size += int64(n)
		return nil
	}
	// Remove a partial line. If that fails the file cannot be trusted any more.
	if truncErr := a.file.Truncate(a.size); truncErr != nil {
		a.broken = fmt.Errorf("evidence archive is damaged: %w", truncErr)
	} else if _, seekErr := a.file.Seek(a.size, io.SeekStart); seekErr != nil {
		a.broken = fmt.Errorf("evidence archive is damaged: %w", seekErr)
	}
	return fmt.Errorf("evidence archive: %w", err)
}

func (a *archive) path() string { return filepath.Clean(a.file.Name()) }

// VerifyArchive checks a whole archive file. It reads one record at a time, so its
// memory use does not depend on the size of the file.
func VerifyArchive(r io.Reader) (VerifyResult, error) {
	in := bufio.NewReader(r)
	var previous string
	count := 0
	for {
		line, err := in.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(bytes.TrimSpace(line)) == 0 {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return VerifyResult{}, err
		}
		bad := func(message string) (VerifyResult, error) {
			return VerifyResult{TotalRecords: count, ErrorAtIndex: count, Message: message}, nil
		}
		var rec Record
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber() // a float64 would change large numbers, and with them the hash
		if dec.Decode(&rec) != nil || rec.Envelope == nil {
			return bad(fmt.Sprintf("record %d is unreadable", count))
		}
		if rec.Index != count || rec.PreviousHash != previous {
			return bad(fmt.Sprintf("chain break at record %d", count))
		}
		if computeRecordHash(rec) != rec.Hash {
			return bad(fmt.Sprintf("hash mismatch at record %d", count))
		}
		previous = rec.Hash
		count++
	}
	return VerifyResult{Valid: true, TotalRecords: count, Message: "evidence archive integrity verified"}, nil
}
