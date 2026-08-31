package server

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/LoopCh/localBuffer/internal/store"
	qrcode "github.com/skip2/go-qrcode"
)

// maxInlineText is the largest piece of text kept as a text item. Anything
// bigger is stored as a .txt file so the UI never has to render a novel.
const maxInlineText = 256 << 10

// textPreviewLimit caps how much text travels in list responses and live
// updates; the full body is always available from the raw endpoint.
const textPreviewLimit = 4000

// publicItem is the wire form of a store item.
type publicItem struct {
	*store.Item
	Truncated bool `json:"truncated,omitempty"`
}

func toPublic(it *store.Item) publicItem {
	out := publicItem{Item: it}
	if it.Kind == store.KindText && utf8.RuneCountInString(it.Text) > textPreviewLimit {
		runes := []rune(it.Text)
		clipped := *it
		clipped.Text = string(runes[:textPreviewLimit])
		out.Item = &clipped
		out.Truncated = true
	}
	return out
}

func toPublicList(items []*store.Item) []publicItem {
	out := make([]publicItem, 0, len(items))
	for _, it := range items {
		out = append(out, toPublic(it))
	}
	return out
}

// --- auth ------------------------------------------------------------------

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.auth.required() {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if !s.auth.allowAttempt(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, slow down")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !s.auth.checkPassword(body.Password) {
		writeError(w, http.StatusUnauthorized, "wrong password")
		return
	}
	s.auth.setCookie(w, r, s.isSecureRequest(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.auth.clearCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	authed := s.auth.authorized(r)
	resp := map[string]any{
		"version":       Version,
		"authRequired":  s.auth.required(),
		"authenticated": authed,
		"maxUpload":     s.cfg.MaxUpload,
		"ttlSeconds":    int64(s.cfg.TTL.Seconds()),
		"maxItems":      s.cfg.MaxItems,
		"quota":         s.cfg.Quota,
		"defaultRoom":   DefaultRoom,
	}
	if authed {
		resp["stats"] = s.store.Stats()
		resp["shareURLs"] = s.lanURLs(r)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleShare returns the URLs a second device can use to reach this room,
// optionally carrying a session token so the phone does not have to type the
// password.
func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	room := normalizeRoom(r.URL.Query().Get("room"))
	withToken, _ := strconv.ParseBool(r.URL.Query().Get("token"))

	urls := s.lanURLs(r)
	if len(urls) == 0 {
		urls = []string{s.requestBaseURL(r)}
	}
	suffix := "/r/" + room
	if withToken && s.auth.required() {
		suffix += "?token=" + s.auth.sign(time.Now().Add(24*time.Hour))
	}
	out := make([]string, 0, len(urls))
	for _, u := range urls {
		out = append(out, u+suffix)
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": room, "urls": out})
}

func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	text := r.URL.Query().Get("text")
	if text == "" || len(text) > 1200 {
		writeError(w, http.StatusBadRequest, "text query parameter required (max 1200 bytes)")
		return
	}
	png, err := qrcode.Encode(text, qrcode.Medium, 512)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not render QR code")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(png)
}

// --- items -----------------------------------------------------------------

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request) {
	room := normalizeRoom(r.URL.Query().Get("room"))
	writeJSON(w, http.StatusOK, s.roomState(room))
}

func (s *Server) roomState(room string) map[string]any {
	return map[string]any{
		"room":   room,
		"items":  toPublicList(s.store.List(room)),
		"online": s.hub.count(room),
		"stats":  s.store.Stats(),
	}
}

func (s *Server) handleCreateItem(w http.ResponseWriter, r *http.Request) {
	if s.cfg.MaxUpload > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUpload)
	}
	room := normalizeRoom(r.URL.Query().Get("room"))
	from := sanitizeLabel(r.Header.Get("X-Device"), 40)
	// Scripts that cannot set headers can name the device in the query string.
	if q := r.URL.Query().Get("from"); q != "" {
		from = sanitizeLabel(q, 40)
	}

	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var (
		created []*store.Item
		err     error
	)
	switch {
	case strings.HasPrefix(ct, "multipart/"):
		created, err = s.createFromMultipart(r, room, from)
	case ct == "application/json":
		created, err = s.createFromJSON(r, room, from)
	default:
		created, err = s.createFromRawBody(r, room, from)
	}
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("upload exceeds the %s limit", humanBytes(s.cfg.MaxUpload)))
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(created) == 0 {
		writeError(w, http.StatusBadRequest, "nothing to store: send text or at least one file")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"items": toPublicList(created)})
}

// createFromMultipart streams each part straight to disk instead of buffering
// the whole request, so uploads are bounded by the size limit, not by RAM.
func (s *Server) createFromMultipart(r *http.Request, room, from string) ([]*store.Item, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, fmt.Errorf("malformed multipart request")
	}
	var created []*store.Item
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return created, err
		}
		filename := part.FileName()
		if filename == "" {
			// A plain form field: room/from must arrive before the files.
			value, err := io.ReadAll(io.LimitReader(part, maxInlineText+1))
			part.Close()
			if err != nil {
				return created, err
			}
			switch part.FormName() {
			case "room":
				room = normalizeRoom(string(value))
			case "from":
				from = sanitizeLabel(string(value), 40)
			case "text":
				if strings.TrimSpace(string(value)) != "" {
					it, err := s.addText(room, string(value), from)
					if err != nil {
						return created, err
					}
					created = append(created, it)
				}
			}
			continue
		}
		name := sanitizeFilename(filename)
		it, err := s.store.AddFile(room, name, detectMIME(part.Header.Get("Content-Type"), name), from, part)
		part.Close()
		if err != nil {
			return created, err
		}
		created = append(created, it)
	}
	return created, nil
}

func (s *Server) createFromJSON(r *http.Request, room, from string) ([]*store.Item, error) {
	var body struct {
		Text string `json:"text"`
		Room string `json:"room"`
		From string `json:"from"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Room != "" {
		room = normalizeRoom(body.Room)
	}
	if body.From != "" {
		from = sanitizeLabel(body.From, 40)
	}
	if strings.TrimSpace(body.Text) == "" {
		return nil, fmt.Errorf("text must not be empty")
	}
	it, err := s.addText(room, body.Text, from)
	if err != nil {
		return nil, err
	}
	return []*store.Item{it}, nil
}

// createFromRawBody accepts `curl --data-binary @file` style requests. A
// filename can be supplied with the X-Filename header; without one the body is
// treated as text.
func (s *Server) createFromRawBody(r *http.Request, room, from string) ([]*store.Item, error) {
	if name := sanitizeFilename(r.Header.Get("X-Filename")); name != "" {
		it, err := s.store.AddFile(room, name, detectMIME(r.Header.Get("Content-Type"), name), from, r.Body)
		if err != nil {
			return nil, err
		}
		return []*store.Item{it}, nil
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil, fmt.Errorf("empty request body")
	}
	it, err := s.addText(room, string(data), from)
	if err != nil {
		return nil, err
	}
	return []*store.Item{it}, nil
}

// addText stores short text inline and spills anything longer into a .txt file
// so the feed stays light.
func (s *Server) addText(room, text, from string) (*store.Item, error) {
	if len(text) <= maxInlineText {
		return s.store.AddText(room, text, from)
	}
	name := fmt.Sprintf("text-%s.txt", time.Now().UTC().Format("20060102-150405"))
	return s.store.AddFile(room, name, "text/plain; charset=utf-8", from, strings.NewReader(text))
}

func (s *Server) handleRawItem(w http.ResponseWriter, r *http.Request) {
	it, err := s.store.Get(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "item not found")
		return
	}
	download, _ := strconv.ParseBool(r.URL.Query().Get("dl"))

	// User-supplied bytes never run in this origin: everything is sandboxed,
	// and anything not known-safe is forced to download.
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if it.Kind == store.KindText {
		name := fmt.Sprintf("note-%s.txt", it.ID)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", disposition(download, name))
		w.Header().Set("Content-Length", strconv.Itoa(len(it.Text)))
		io.WriteString(w, it.Text)
		return
	}

	f, err := os.Open(s.store.BlobPath(it.ID))
	if err != nil {
		writeError(w, http.StatusNotFound, "file payload is gone")
		return
	}
	defer f.Close()

	ctype := it.MIME
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", disposition(download || !it.Inline, it.Name))
	// ServeContent gives us range requests, so video and audio can be scrubbed.
	http.ServeContent(w, r, "", it.CreatedAt, f)
}

func disposition(attachment bool, name string) string {
	kind := "inline"
	if attachment {
		kind = "attachment"
	}
	if name == "" {
		name = "file"
	}
	return mime.FormatMediaType(kind, map[string]string{"filename": name})
}

func (s *Server) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Delete(r.PathValue("id")); err != nil {
		writeError(w, http.StatusNotFound, "item not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePinItem(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pinned bool `json:"pinned"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&body)
	it, err := s.store.SetPinned(r.PathValue("id"), body.Pinned)
	if err != nil {
		writeError(w, http.StatusNotFound, "item not found")
		return
	}
	writeJSON(w, http.StatusOK, toPublic(it))
}

// --- rooms -----------------------------------------------------------------

func (s *Server) handleRooms(w http.ResponseWriter, r *http.Request) {
	rooms := s.store.Rooms()
	out := make([]map[string]any, 0, len(rooms))
	for _, room := range rooms {
		out = append(out, map[string]any{
			"name": room.Name, "items": room.Items, "last": room.Last,
			"online": s.hub.count(room.Name),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": out})
}

func (s *Server) handleClearRoom(w http.ResponseWriter, r *http.Request) {
	room := normalizeRoom(r.PathValue("room"))
	force, _ := strconv.ParseBool(r.URL.Query().Get("force"))
	n, err := s.store.Clear(room, force)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not clear the room")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": n})
}

// handleRoomZip streams every item of a room as one archive.
func (s *Server) handleRoomZip(w http.ResponseWriter, r *http.Request) {
	room := normalizeRoom(r.PathValue("room"))
	items := s.store.List(room)
	if len(items) == 0 {
		writeError(w, http.StatusNotFound, "this room is empty")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", disposition(true,
		fmt.Sprintf("localbuffer-%s-%s.zip", room, time.Now().Format("20060102-150405"))))

	zw := zip.NewWriter(w)
	defer zw.Close()

	used := map[string]int{}
	for i := len(items) - 1; i >= 0; i-- { // oldest first inside the archive
		it := items[i]
		name := it.Name
		if it.Kind == store.KindText {
			name = fmt.Sprintf("note-%s.txt", it.CreatedAt.Format("20060102-150405"))
		}
		name = uniqueName(used, name)

		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: it.CreatedAt}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return
		}
		if it.Kind == store.KindText {
			io.WriteString(fw, it.Text)
			continue
		}
		f, err := os.Open(s.store.BlobPath(it.ID))
		if err != nil {
			continue
		}
		io.Copy(fw, f)
		f.Close()
	}
}

// uniqueName disambiguates repeated filenames inside one archive.
func uniqueName(used map[string]int, name string) string {
	if name == "" {
		name = "file"
	}
	if n, seen := used[name]; seen {
		used[name] = n + 1
		ext := filepath.Ext(name)
		return fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
	}
	used[name] = 1
	return name
}

// --- events ----------------------------------------------------------------

// publishRoom pushes the current room state to everyone watching it.
func (s *Server) publishRoom(room string) {
	payload, err := json.Marshal(s.roomState(room))
	if err != nil {
		return
	}
	frame := append([]byte("event: state\ndata: "), payload...)
	frame = append(frame, '\n', '\n')
	s.hub.broadcast(room, frame)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	room := normalizeRoom(r.URL.Query().Get("room"))
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // don't let nginx buffer the stream

	rc := http.NewResponseController(w)
	// The stream is long-lived; drop the default write deadline if any.
	rc.SetWriteDeadline(time.Time{})

	sub := s.hub.subscribe(room)
	defer s.hub.unsubscribe(sub)

	// Tell the room someone joined, and hand the newcomer the current state.
	s.publishRoom(room)

	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			// Announce the departure to whoever is left.
			go s.publishRoom(room)
			return
		case frame := <-sub.ch:
			if _, err := w.Write(frame); err != nil {
				return
			}
			rc.Flush()
		case <-keepalive.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			rc.Flush()
		}
	}
}

// --- sanitising ------------------------------------------------------------

// sanitizeFilename reduces a client-supplied name to a plain base name with no
// path components or control characters.
func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' {
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return "file"
	}
	if len(name) > 180 {
		ext := filepath.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		name = name[:180-len(ext)] + ext
	}
	return name
}

// sanitizeLabel cleans a free-form display string such as a device name.
func sanitizeLabel(s string, max int) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// detectMIME trusts the browser's type when it gave a useful one and otherwise
// guesses from the extension.
func detectMIME(declared, filename string) string {
	declared = strings.TrimSpace(declared)
	if declared != "" && declared != "application/octet-stream" {
		if mt, _, err := mime.ParseMediaType(declared); err == nil {
			return mt
		}
	}
	if ext := filepath.Ext(filename); ext != "" {
		if guess := mime.TypeByExtension(ext); guess != "" {
			if mt, _, err := mime.ParseMediaType(guess); err == nil {
				return mt
			}
		}
	}
	return "application/octet-stream"
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.0f %ciB", float64(n)/float64(div), "KMGT"[exp])
}
