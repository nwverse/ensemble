package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSessionItemsBoundedWindow(t *testing.T) {
	b := New(Options{Now: func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }})
	st := &sessionState{
		binding:  SessionBinding{SessionID: "pac-asst-memtest"},
		status:   "done",
		itemByID: map[string]Item{},
		sentIDs:  map[string]sentRecord{},
	}
	payload := strings.Repeat("large transcript item payload ", 64)
	b.mu.Lock()
	for i := 0; i < 800; i++ {
		b.appendItemLocked(st, "assistant", "text", payload, "", "", "", nil, false)
	}
	itemsLen := len(st.items)
	mapLen := len(st.itemByID)
	firstSeq := st.items[0].Seq
	lastSeq := st.items[len(st.items)-1].Seq
	_, oldExists := st.itemByID[fmt.Sprintf("pac-asst-memtest-%d", 1)]
	_, newestExists := st.itemByID[fmt.Sprintf("pac-asst-memtest-%d", 800)]
	b.mu.Unlock()

	if itemsLen != 512 || mapLen != 512 {
		t.Fatalf("retained items=%d itemByID=%d, want 512 / 512", itemsLen, mapLen)
	}
	if firstSeq != 289 || lastSeq != 800 || oldExists || !newestExists {
		t.Fatalf("window bounds unexpected: firstSeq=%d lastSeq=%d oldExists=%v newestExists=%v",
			firstSeq, lastSeq, oldExists, newestExists)
	}
}
