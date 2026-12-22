package entities

import (
	"strings"
	"testing"
)

func TestMessageLogTruncatesAndKeepsAByteBudget(t *testing.T) {
	log := NewMessageLog(1000)
	big := strings.Repeat("a", 64<<10)

	for i := 0; i < 1000; i++ {
		log.Append(DirectionIncoming, Message{Type: 2, Payload: map[string]any{"data": big}}, big, big, "")
	}

	entries := log.GetAllEntries()
	total := 0
	for _, entry := range entries {
		total += len(entry.Wire) + len(entry.RawMessage)
		if len(entry.Wire) > MaxLoggedFrameBytes+64 || !strings.Contains(entry.Wire, "truncated") {
			t.Fatalf("frame of %d bytes", len(entry.Wire))
		}
		if _, kept := entry.Payload["data"]; kept {
			t.Fatal("the payload of a truncated frame must not be kept")
		}
	}
	if total > maxLogBytes || len(entries) == 0 || entries[len(entries)-1].Seq != 1000 {
		t.Errorf("%d entries, %d bytes", len(entries), total)
	}
}
