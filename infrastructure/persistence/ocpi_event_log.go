package persistence

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"EV-Client-Simulator/app/domain/entities"
)

const (
	// maxLineBytes bounds a JSONL line, when writing and when loading. A 1 MiB
	// push fits even after JSON escaping.
	maxLineBytes = 8 << 20
	// maxLogFileBytes is when the log rotates; one older file is kept.
	maxLogFileBytes = 16 << 20
)

// OCPIEventLog appends events to a JSONL file so the feed survives restarts.
type OCPIEventLog struct {
	path string
	mu   sync.Mutex
}

// NewOCPIEventLog creates an event log backed by the given file path.
func NewOCPIEventLog(path string) *OCPIEventLog {
	return &OCPIEventLog{path: path}
}

// Path returns the backing file path.
func (l *OCPIEventLog) Path() string {
	return l.path
}

// Append writes a single event as one JSON line.
func (l *OCPIEventLog) Append(event entities.OCPIEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}

	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	// Better an event without its bodies than a line the loader cannot read.
	if len(line) >= maxLineBytes {
		event.Body, event.ResponseBody = json.RawMessage(`"truncated"`), nil
		if line, err = json.Marshal(event); err != nil {
			return err
		}
	}

	if info, err := os.Stat(l.path); err == nil && info.Size()+int64(len(line)) >= maxLogFileBytes {
		if err := os.Rename(l.path, l.path+".1"); err != nil {
			return err
		}
	}

	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	// The mode above only applies to new files.
	if err := file.Chmod(0o600); err != nil {
		return err
	}

	_, err = file.Write(append(line, '\n'))
	return err
}

// LoadTail reads the last `limit` events from the log and its older file.
// Malformed and oversized lines are skipped, so they never block startup.
func (l *OCPIEventLog) LoadTail(limit int) ([]entities.OCPIEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	events := make([]entities.OCPIEvent, 0, limit)
	for _, path := range []string{l.path + ".1", l.path} {
		if err := readEvents(path, func(event entities.OCPIEvent) {
			events = append(events, event)
			if limit > 0 && len(events) > limit {
				events = events[1:]
			}
		}); err != nil {
			return events, err
		}
	}
	return events, nil
}

func readEvents(path string, keep func(entities.OCPIEvent)) error {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64<<10)
	var line []byte
	oversized := false
	for {
		chunk, err := reader.ReadSlice('\n')
		if !oversized {
			line = append(line, chunk...)
			oversized = len(line) > maxLineBytes
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}

		if !oversized && len(line) > 0 {
			var event entities.OCPIEvent
			if json.Unmarshal(line, &event) == nil {
				keep(event)
			}
		}
		line, oversized = line[:0], false

		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
