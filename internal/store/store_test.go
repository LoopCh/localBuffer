package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T, opts Options) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestAddTextAndList(t *testing.T) {
	s := newStore(t, Options{})

	if _, err := s.AddText("main", "hello", "laptop"); err != nil {
		t.Fatalf("AddText: %v", err)
	}
	if _, err := s.AddText("main", "world", "phone"); err != nil {
		t.Fatalf("AddText: %v", err)
	}
	if _, err := s.AddText("other", "elsewhere", ""); err != nil {
		t.Fatalf("AddText: %v", err)
	}

	items := s.List("main")
	if len(items) != 2 {
		t.Fatalf("List(main) = %d items, want 2", len(items))
	}
	if items[0].Text != "world" {
		t.Errorf("newest item = %q, want %q (newest first)", items[0].Text, "world")
	}
	if items[0].From != "phone" {
		t.Errorf("From = %q, want %q", items[0].From, "phone")
	}
	if got := len(s.List("other")); got != 1 {
		t.Errorf("rooms are not isolated: List(other) = %d items, want 1", got)
	}
}

func TestAddFileStoresBlob(t *testing.T) {
	s := newStore(t, Options{})

	it, err := s.AddFile("main", "notes.txt", "text/plain", "laptop", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("AddFile: %v", err)
	}
	if it.Size != 7 {
		t.Errorf("Size = %d, want 7", it.Size)
	}
	data, err := os.ReadFile(s.BlobPath(it.ID))
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if string(data) != "payload" {
		t.Errorf("blob = %q, want %q", data, "payload")
	}
	if !it.Inline {
		// text/plain is not in the inline-safe list, so it must download.
		t.Log("text/plain is served as a download, as expected")
	}
}

func TestDeleteRemovesBlob(t *testing.T) {
	s := newStore(t, Options{})
	it, _ := s.AddFile("main", "a.bin", "application/octet-stream", "", strings.NewReader("x"))

	if err := s.Delete(it.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Get(it.ID); err != ErrNotFound {
		t.Errorf("Get after delete = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(s.BlobPath(it.ID)); !os.IsNotExist(err) {
		t.Errorf("blob still on disk after delete")
	}
	if err := s.Delete("nope"); err != ErrNotFound {
		t.Errorf("Delete(unknown) = %v, want ErrNotFound", err)
	}
}

func TestClearKeepsPinned(t *testing.T) {
	s := newStore(t, Options{})
	keep, _ := s.AddText("main", "keep me", "")
	s.AddText("main", "drop me", "")
	if _, err := s.SetPinned(keep.ID, true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}

	n, err := s.Clear("main", false)
	if err != nil {
		t.Fatalf("Clear: %v", err)
	}
	if n != 1 {
		t.Errorf("Clear removed %d items, want 1", n)
	}
	items := s.List("main")
	if len(items) != 1 || items[0].ID != keep.ID {
		t.Fatalf("pinned item did not survive Clear: %+v", items)
	}

	if n, _ := s.Clear("main", true); n != 1 {
		t.Errorf("forced Clear removed %d items, want 1", n)
	}
}

func TestPinClearsExpiry(t *testing.T) {
	s := newStore(t, Options{TTL: time.Hour})
	it, _ := s.AddText("main", "text", "")
	if it.ExpiresAt == nil {
		t.Fatal("item created with TTL has no expiry")
	}

	pinned, _ := s.SetPinned(it.ID, true)
	if pinned.ExpiresAt != nil {
		t.Errorf("pinned item still expires at %v", pinned.ExpiresAt)
	}
	unpinned, _ := s.SetPinned(it.ID, false)
	if unpinned.ExpiresAt == nil {
		t.Error("unpinned item did not get its expiry back")
	}
}

func TestSweepDropsExpired(t *testing.T) {
	s := newStore(t, Options{TTL: time.Millisecond})
	s.AddText("main", "ephemeral", "")
	pinned, _ := s.AddText("main", "pinned", "")
	s.SetPinned(pinned.ID, true)

	time.Sleep(5 * time.Millisecond)
	if n := s.Sweep(); n != 1 {
		t.Fatalf("Sweep removed %d items, want 1", n)
	}
	if got := len(s.List("main")); got != 1 {
		t.Errorf("after sweep %d items remain, want 1 (the pinned one)", got)
	}
}

func TestMaxItemsEvictsOldestUnpinned(t *testing.T) {
	s := newStore(t, Options{MaxItems: 3})
	first, _ := s.AddText("main", "one", "")
	s.SetPinned(first.ID, true)
	for _, text := range []string{"two", "three", "four", "five"} {
		s.AddText("main", text, "")
	}

	items := s.List("main")
	if len(items) != 3 {
		t.Fatalf("room holds %d items, want the cap of 3", len(items))
	}
	if _, err := s.Get(first.ID); err != nil {
		t.Error("pinned item was evicted by the item cap")
	}
	if items[0].Text != "five" {
		t.Errorf("newest item = %q, want %q", items[0].Text, "five")
	}
}

func TestQuotaEvictsOldestFiles(t *testing.T) {
	s := newStore(t, Options{Quota: 10})
	old, _ := s.AddFile("main", "old.bin", "", "", strings.NewReader(strings.Repeat("a", 6)))
	s.AddFile("main", "new.bin", "", "", strings.NewReader(strings.Repeat("b", 6)))

	if _, err := s.Get(old.ID); err != ErrNotFound {
		t.Errorf("quota did not evict the oldest file (12 bytes stored, quota 10)")
	}
	if got := s.Stats().Bytes; got != 6 {
		t.Errorf("Stats().Bytes = %d, want 6", got)
	}
}

func TestReopenRestoresItems(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	text, _ := s.AddText("main", "survive me", "laptop")
	file, _ := s.AddFile("main", "f.bin", "application/octet-stream", "", strings.NewReader("data"))

	reopened, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := len(reopened.List("main")); got != 2 {
		t.Fatalf("after reopen: %d items, want 2", got)
	}
	if it, err := reopened.Get(text.ID); err != nil || it.Text != "survive me" {
		t.Errorf("text item did not survive the restart: %+v %v", it, err)
	}
	if it, err := reopened.Get(file.ID); err != nil || it.Size != 4 {
		t.Errorf("file item did not survive the restart: %+v %v", it, err)
	}
}

func TestOpenDropsOrphanBlobsAndIndexGaps(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, Options{})
	it, _ := s.AddFile("main", "f.bin", "", "", strings.NewReader("data"))

	// Simulate a crash: the blob disappears, and a stray blob is left behind.
	os.Remove(s.BlobPath(it.ID))
	orphan := filepath.Join(dir, "blobs", "orphan-blob")
	os.WriteFile(orphan, []byte("junk"), 0o600)

	reopened, err := Open(dir, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := len(reopened.List("main")); got != 0 {
		t.Errorf("index entry without a blob survived: %d items", got)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan blob was not swept")
	}
}

func TestNotifyFiresOnMutation(t *testing.T) {
	s := newStore(t, Options{})
	rooms := make(chan string, 4)
	s.Notify = func(room string) { rooms <- room }

	it, _ := s.AddText("work", "hi", "")
	s.Delete(it.ID)

	for i := 0; i < 2; i++ {
		select {
		case room := <-rooms:
			if room != "work" {
				t.Errorf("notified for room %q, want %q", room, "work")
			}
		case <-time.After(time.Second):
			t.Fatal("Notify was not called")
		}
	}
}

func TestInlineSafe(t *testing.T) {
	cases := map[string]bool{
		"image/png":               true,
		"image/jpeg":              true,
		"video/mp4":               true,
		"audio/mpeg":              true,
		"application/pdf":         true,
		"image/svg+xml":           false, // scriptable
		"text/html":               false,
		"application/javascript":  false,
		"application/octet-strea": false,
	}
	for mime, want := range cases {
		if got := inlineSafe(mime); got != want {
			t.Errorf("inlineSafe(%q) = %v, want %v", mime, got, want)
		}
	}
}
