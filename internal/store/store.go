// Package store keeps the shared buffer: item metadata in a single JSON index
// held in memory and mirrored to disk, file payloads as blobs on disk.
//
// The dataset is intentionally small (a buffer, not an archive), so an
// in-memory slice plus atomic index rewrites beats pulling in a database and
// keeps the binary dependency-free and trivially backup-able.
package store

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrNotFound is returned when an item id is unknown.
var ErrNotFound = errors.New("item not found")

// Kind discriminates the two payload shapes an item can have.
const (
	KindText = "text"
	KindFile = "file"
)

// Item is one entry in the buffer. It is serialised straight to the API, so
// json tags match the field names the frontend reads.
type Item struct {
	ID        string     `json:"id"`
	Room      string     `json:"room"`
	Kind      string     `json:"kind"`
	Text      string     `json:"text,omitempty"`
	Name      string     `json:"name,omitempty"`
	Size      int64      `json:"size"`
	MIME      string     `json:"mime,omitempty"`
	Inline    bool       `json:"inline"` // safe to render in an <img>/<video> tag
	Pinned    bool       `json:"pinned"`
	From      string     `json:"from,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

// Options configure retention. Zero values mean "no limit".
type Options struct {
	TTL      time.Duration
	MaxItems int
	Quota    int64
}

// Store is a concurrency-safe collection of items backed by a data directory.
type Store struct {
	dir  string
	opts Options

	mu    sync.RWMutex
	items []*Item // newest last
	byID  map[string]*Item
	bytes int64 // total blob bytes currently on disk

	// Notify is called after every mutation with the affected room. It must
	// not call back into the store.
	Notify func(room string)
}

// Open loads (or creates) a store rooted at dir.
func Open(dir string, opts Options) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	s := &Store{
		dir:   dir,
		opts:  opts,
		byID:  map[string]*Item{},
		items: []*Item{},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	// A crash between blob write and index write can leave orphans behind.
	s.sweepOrphans()
	return s, nil
}

func (s *Store) indexPath() string { return filepath.Join(s.dir, "index.json") }

func (s *Store) blobPath(id string) string {
	return filepath.Join(s.dir, "blobs", id)
}

func (s *Store) load() error {
	data, err := os.ReadFile(s.indexPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read index: %w", err)
	}
	var items []*Item
	if err := json.Unmarshal(data, &items); err != nil {
		return fmt.Errorf("parse index: %w", err)
	}
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		// Drop entries whose blob vanished underneath us.
		if it.Kind == KindFile {
			st, err := os.Stat(s.blobPath(it.ID))
			if err != nil {
				continue
			}
			it.Size = st.Size()
			s.bytes += it.Size
		}
		s.items = append(s.items, it)
		s.byID[it.ID] = it
	}
	sort.SliceStable(s.items, func(i, j int) bool {
		return s.items[i].CreatedAt.Before(s.items[j].CreatedAt)
	})
	return nil
}

// sweepOrphans removes blobs that no index entry references.
func (s *Store) sweepOrphans() {
	entries, err := os.ReadDir(filepath.Join(s.dir, "blobs"))
	if err != nil {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".part") {
			os.Remove(s.blobPath(name))
			continue
		}
		if _, ok := s.byID[name]; !ok {
			os.Remove(s.blobPath(name))
		}
	}
}

// persist writes the index atomically. Callers must hold the write lock.
func (s *Store) persist() error {
	data, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.indexPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.indexPath())
}

// NewID returns a short, URL-safe, unguessable identifier.
func NewID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic("localbuffer: no entropy available: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Store) expiryFor(now time.Time) *time.Time {
	if s.opts.TTL <= 0 {
		return nil
	}
	t := now.Add(s.opts.TTL)
	return &t
}

// AddText stores a text item.
func (s *Store) AddText(room, text, from string) (*Item, error) {
	now := time.Now().UTC()
	it := &Item{
		ID:        NewID(),
		Room:      room,
		Kind:      KindText,
		Text:      text,
		Size:      int64(len(text)),
		From:      from,
		CreatedAt: now,
		ExpiresAt: s.expiryFor(now),
	}
	return s.insert(it)
}

// AddFile streams r into a blob and stores the matching item. The blob is
// written to a temporary name first so a failed or oversized upload never
// becomes a visible item.
func (s *Store) AddFile(room, name, mime, from string, r io.Reader) (*Item, error) {
	id := NewID()
	tmp := s.blobPath(id + ".part")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	size, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(tmp)
		return nil, errors.Join(copyErr, closeErr)
	}
	if err := os.Rename(tmp, s.blobPath(id)); err != nil {
		os.Remove(tmp)
		return nil, err
	}

	now := time.Now().UTC()
	it := &Item{
		ID:        id,
		Room:      room,
		Kind:      KindFile,
		Name:      name,
		Size:      size,
		MIME:      mime,
		Inline:    inlineSafe(mime),
		From:      from,
		CreatedAt: now,
		ExpiresAt: s.expiryFor(now),
	}
	added, err := s.insert(it)
	if err != nil {
		os.Remove(s.blobPath(id))
		return nil, err
	}
	return added, nil
}

func (s *Store) insert(it *Item) (*Item, error) {
	s.mu.Lock()
	s.items = append(s.items, it)
	s.byID[it.ID] = it
	if it.Kind == KindFile {
		s.bytes += it.Size
	}
	s.enforceLimitsLocked(time.Now())
	err := s.persist()
	s.mu.Unlock()

	s.notify(it.Room)
	if err != nil {
		return it, fmt.Errorf("persist index: %w", err)
	}
	return it, nil
}

func (s *Store) notify(room string) {
	if s.Notify != nil {
		s.Notify(room)
	}
}

// List returns the items of a room, newest first.
func (s *Store) List(room string) []*Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Item, 0, len(s.items))
	for i := len(s.items) - 1; i >= 0; i-- {
		if s.items[i].Room == room {
			cp := *s.items[i]
			out = append(out, &cp)
		}
	}
	return out
}

// Rooms returns every room that currently holds at least one item, with its
// item count, ordered by most recent activity.
type RoomInfo struct {
	Name  string    `json:"name"`
	Items int       `json:"items"`
	Last  time.Time `json:"last"`
}

func (s *Store) Rooms() []RoomInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byName := map[string]*RoomInfo{}
	for _, it := range s.items {
		r, ok := byName[it.Room]
		if !ok {
			r = &RoomInfo{Name: it.Room}
			byName[it.Room] = r
		}
		r.Items++
		if it.CreatedAt.After(r.Last) {
			r.Last = it.CreatedAt
		}
	}
	out := make([]RoomInfo, 0, len(byName))
	for _, r := range byName {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Last.After(out[j].Last) })
	return out
}

// Get returns a copy of one item.
func (s *Store) Get(id string) (*Item, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	it, ok := s.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := *it
	return &cp, nil
}

// BlobPath returns the on-disk path of a file item's payload.
func (s *Store) BlobPath(id string) string { return s.blobPath(id) }

// Delete removes one item and its blob.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	it, ok := s.byID[id]
	if !ok {
		s.mu.Unlock()
		return ErrNotFound
	}
	room := it.Room
	s.removeLocked(it)
	err := s.persist()
	s.mu.Unlock()

	s.notify(room)
	return err
}

// Clear removes every item of a room. Pinned items survive unless force is set.
func (s *Store) Clear(room string, force bool) (int, error) {
	s.mu.Lock()
	var doomed []*Item
	for _, it := range s.items {
		if it.Room == room && (force || !it.Pinned) {
			doomed = append(doomed, it)
		}
	}
	for _, it := range doomed {
		s.removeLocked(it)
	}
	err := s.persist()
	s.mu.Unlock()

	if len(doomed) > 0 {
		s.notify(room)
	}
	return len(doomed), err
}

// SetPinned pins or unpins an item. Pinned items are exempt from expiry and
// from the per-room cap.
func (s *Store) SetPinned(id string, pinned bool) (*Item, error) {
	s.mu.Lock()
	it, ok := s.byID[id]
	if !ok {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	it.Pinned = pinned
	if pinned {
		it.ExpiresAt = nil
	} else if s.opts.TTL > 0 {
		t := it.CreatedAt.Add(s.opts.TTL)
		if t.Before(time.Now()) {
			t = time.Now().Add(s.opts.TTL)
		}
		it.ExpiresAt = &t
	}
	cp := *it
	err := s.persist()
	room := it.Room
	s.mu.Unlock()

	s.notify(room)
	return &cp, err
}

// removeLocked drops an item from the indexes and deletes its blob.
func (s *Store) removeLocked(it *Item) {
	for i, cur := range s.items {
		if cur == it {
			s.items = append(s.items[:i], s.items[i+1:]...)
			break
		}
	}
	delete(s.byID, it.ID)
	if it.Kind == KindFile {
		s.bytes -= it.Size
		os.Remove(s.blobPath(it.ID))
	}
}

// Sweep drops expired items and re-applies the size limits. It is called both
// on every insert and periodically by the janitor.
func (s *Store) Sweep() int {
	s.mu.Lock()
	before := len(s.items)
	rooms := s.enforceLimitsLocked(time.Now())
	removed := before - len(s.items)
	if removed > 0 {
		s.persist()
	}
	s.mu.Unlock()

	for room := range rooms {
		s.notify(room)
	}
	return removed
}

// enforceLimitsLocked applies TTL, per-room caps and the global quota. It
// returns the set of rooms it touched. Callers must hold the write lock.
func (s *Store) enforceLimitsLocked(now time.Time) map[string]bool {
	touched := map[string]bool{}

	// 1. Expired items.
	for _, it := range append([]*Item(nil), s.items...) {
		if it.Pinned || it.ExpiresAt == nil {
			continue
		}
		if now.After(*it.ExpiresAt) {
			touched[it.Room] = true
			s.removeLocked(it)
		}
	}

	// 2. Per-room item cap, oldest unpinned first.
	if s.opts.MaxItems > 0 {
		counts := map[string]int{}
		for _, it := range s.items {
			counts[it.Room]++
		}
		for room, n := range counts {
			for n > s.opts.MaxItems {
				victim := s.oldestUnpinnedLocked(room)
				if victim == nil {
					break
				}
				touched[room] = true
				s.removeLocked(victim)
				n--
			}
		}
	}

	// 3. Global disk quota, oldest unpinned file anywhere first.
	if s.opts.Quota > 0 {
		for s.bytes > s.opts.Quota {
			victim := s.oldestUnpinnedLocked("")
			if victim == nil {
				break
			}
			touched[victim.Room] = true
			s.removeLocked(victim)
		}
	}
	return touched
}

// oldestUnpinnedLocked finds the oldest unpinned item, optionally limited to a
// room. Returns nil when every candidate is pinned.
func (s *Store) oldestUnpinnedLocked(room string) *Item {
	for _, it := range s.items {
		if it.Pinned {
			continue
		}
		if room != "" && it.Room != room {
			continue
		}
		return it // s.items is kept in insertion (chronological) order
	}
	return nil
}

// Stats reports current usage, for the UI footer and /healthz.
type Stats struct {
	Items int   `json:"items"`
	Bytes int64 `json:"bytes"`
	Rooms int   `json:"rooms"`
}

func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rooms := map[string]struct{}{}
	for _, it := range s.items {
		rooms[it.Room] = struct{}{}
	}
	return Stats{Items: len(s.items), Bytes: s.bytes, Rooms: len(rooms)}
}

// inlineSafe reports whether a MIME type may be rendered directly in the page.
// Anything not on this list is served as a download so a user-supplied file can
// never execute in the app's origin.
func inlineSafe(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	switch mime {
	case "image/svg+xml": // scriptable, never inline
		return false
	case "application/pdf":
		return true
	}
	return strings.HasPrefix(mime, "image/") ||
		strings.HasPrefix(mime, "video/") ||
		strings.HasPrefix(mime, "audio/")
}
