package persistence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"EV-Client-Simulator/app/domain/entities"
)

func body(size int) json.RawMessage {
	return json.RawMessage(`"` + strings.Repeat("<", size) + `"`)
}

func TestEventLogStaysLoadableAndBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log := NewOCPIEventLog(path)

	// Escaping grows this well past what the loader accepts in one line.
	if err := log.Append(entities.OCPIEvent{ID: 1, Body: body(2 << 20), ResponseBody: body(2 << 20)}); err != nil {
		t.Fatal(err)
	}
	// An oversized line left by an older version is skipped.
	file, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	file.WriteString(strings.Repeat("x", maxLineBytes+10) + "\n")
	file.Close()
	if err := log.Append(entities.OCPIEvent{ID: 2}); err != nil {
		t.Fatal(err)
	}

	events, err := log.LoadTail(100)
	if err != nil || len(events) != 2 || events[1].ID != 2 {
		t.Fatalf("loaded %d events: %v", len(events), err)
	}

	for id := int64(3); id < 40; id++ {
		if err := log.Append(entities.OCPIEvent{ID: id, Body: body(100 << 10)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{path, path + ".1"} {
		if info, err := os.Stat(name); err == nil && info.Size() > maxLogFileBytes {
			t.Errorf("%s has %d bytes", filepath.Base(name), info.Size())
		}
	}
	if events, err := log.LoadTail(100); err != nil || len(events) == 0 || events[len(events)-1].ID != 39 {
		t.Errorf("after rotation: %d events, %v", len(events), err)
	}
}
