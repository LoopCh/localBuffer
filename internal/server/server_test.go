package server

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LoopCh/localBuffer/internal/config"
	"github.com/LoopCh/localBuffer/internal/store"
)

// testServer spins up a full server against a temp data dir.
func testServer(t *testing.T, cfg *config.Config) (*httptest.Server, *store.Store) {
	t.Helper()
	if cfg == nil {
		cfg = &config.Config{}
	}
	cfg.DataDir = t.TempDir()
	if cfg.MaxUpload == 0 {
		cfg.MaxUpload = 10 << 20
	}
	st, err := store.Open(cfg.DataDir, store.Options{TTL: cfg.TTL, MaxItems: cfg.MaxItems, Quota: cfg.Quota})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	assets := os.DirFS("../../web")
	srv, err := New(cfg, st, assets, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

func postJSON(t *testing.T, ts *httptest.Server, path string, body any) *http.Response {
	t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", ts.URL+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return res
}

func decode[T any](t *testing.T, res *http.Response) T {
	t.Helper()
	defer res.Body.Close()
	var out T
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return out
}

type itemsResponse struct {
	Room   string `json:"room"`
	Online int    `json:"online"`
	Items  []struct {
		ID        string `json:"id"`
		Kind      string `json:"kind"`
		Text      string `json:"text"`
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		MIME      string `json:"mime"`
		Inline    bool   `json:"inline"`
		Pinned    bool   `json:"pinned"`
		From      string `json:"from"`
		Truncated bool   `json:"truncated"`
	} `json:"items"`
}

func TestPostTextThenListIt(t *testing.T) {
	ts, _ := testServer(t, nil)

	res := postJSON(t, ts, "/api/items?room=main", map[string]string{"text": "hello from the other side"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/items = %d, want 201", res.StatusCode)
	}
	res.Body.Close()

	listed := decode[itemsResponse](t, mustGet(t, ts, "/api/items?room=main"))
	if len(listed.Items) != 1 {
		t.Fatalf("listed %d items, want 1", len(listed.Items))
	}
	if listed.Items[0].Text != "hello from the other side" {
		t.Errorf("text = %q", listed.Items[0].Text)
	}
	if listed.Items[0].Kind != "text" {
		t.Errorf("kind = %q, want text", listed.Items[0].Kind)
	}
}

func TestPostEmptyTextIsRejected(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := postJSON(t, ts, "/api/items", map[string]string{"text": "   "})
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("POST empty text = %d, want 400", res.StatusCode)
	}
}

func TestUploadFileAndDownloadIt(t *testing.T) {
	ts, _ := testServer(t, nil)
	payload := strings.Repeat("localBuffer ", 100)

	res := uploadFile(t, ts, "report.pdf", "application/pdf", payload)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("upload = %d, want 201", res.StatusCode)
	}
	created := decode[itemsResponse](t, res)
	item := created.Items[0]
	if item.Name != "report.pdf" || item.Size != int64(len(payload)) {
		t.Fatalf("stored item = %+v", item)
	}

	got := mustGet(t, ts, "/api/items/"+item.ID+"/raw")
	defer got.Body.Close()
	body, _ := io.ReadAll(got.Body)
	if string(body) != payload {
		t.Errorf("downloaded %d bytes, want %d", len(body), len(payload))
	}
	if ct := got.Header.Get("Content-Type"); ct != "application/pdf" {
		t.Errorf("Content-Type = %q, want application/pdf", ct)
	}
	// PDFs are inline-safe, so they render in the tab unless ?dl=1 is set.
	if cd := got.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "inline") {
		t.Errorf("Content-Disposition = %q, want inline", cd)
	}

	dl := mustGet(t, ts, "/api/items/"+item.ID+"/raw?dl=1")
	defer dl.Body.Close()
	if cd := dl.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Errorf("with ?dl=1 Content-Disposition = %q, want attachment", cd)
	}
}

func TestUnsafeFileIsForcedToDownload(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := uploadFile(t, ts, "evil.html", "text/html", "<script>alert(1)</script>")
	item := decode[itemsResponse](t, res).Items[0]
	if item.Inline {
		t.Error("text/html was marked inline-safe")
	}

	got := mustGet(t, ts, "/api/items/"+item.ID+"/raw")
	defer got.Body.Close()
	if cd := got.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Errorf("html served with %q, want attachment", cd)
	}
	if csp := got.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("CSP = %q, want a sandbox directive", csp)
	}
	if got.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing nosniff on a user-supplied payload")
	}
}

func TestUploadStripsPathFromFilename(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := uploadFile(t, ts, "../../../etc/passwd", "text/plain", "root:x:0:0")
	item := decode[itemsResponse](t, res).Items[0]
	if item.Name != "passwd" {
		t.Errorf("filename = %q, want %q", item.Name, "passwd")
	}
}

func TestUploadOverLimitIsRejected(t *testing.T) {
	ts, _ := testServer(t, &config.Config{MaxUpload: 64})
	res := uploadFile(t, ts, "big.bin", "application/octet-stream", strings.Repeat("x", 4096))
	defer res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized upload = %d, want 413", res.StatusCode)
	}
}

func TestLongTextBecomesAFile(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := postJSON(t, ts, "/api/items", map[string]string{"text": strings.Repeat("a", maxInlineText+10)})
	item := decode[itemsResponse](t, res).Items[0]
	if item.Kind != "file" {
		t.Errorf("kind = %q, want file for oversized text", item.Kind)
	}
	if !strings.HasSuffix(item.Name, ".txt") {
		t.Errorf("name = %q, want a .txt file", item.Name)
	}
}

func TestLongTextIsTruncatedInListings(t *testing.T) {
	ts, _ := testServer(t, nil)
	full := strings.Repeat("b", textPreviewLimit+500)
	postJSON(t, ts, "/api/items", map[string]string{"text": full}).Body.Close()

	listed := decode[itemsResponse](t, mustGet(t, ts, "/api/items"))
	item := listed.Items[0]
	if !item.Truncated || len(item.Text) != textPreviewLimit {
		t.Fatalf("preview len = %d truncated = %v, want %d and true", len(item.Text), item.Truncated, textPreviewLimit)
	}

	raw := mustGet(t, ts, "/api/items/"+item.ID+"/raw")
	defer raw.Body.Close()
	body, _ := io.ReadAll(raw.Body)
	if string(body) != full {
		t.Errorf("raw endpoint returned %d bytes, want the full %d", len(body), len(full))
	}
}

func TestRawBodyUploadForCLI(t *testing.T) {
	ts, _ := testServer(t, nil)

	// `curl --data-binary @file -H "X-Filename: ..."`
	req, _ := http.NewRequest("POST", ts.URL+"/api/items", strings.NewReader("binary-ish"))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Filename", "from-cli.bin")
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	item := decode[itemsResponse](t, res).Items[0]
	if item.Kind != "file" || item.Name != "from-cli.bin" {
		t.Errorf("item = %+v, want a file named from-cli.bin", item)
	}

	// `curl --data "some text"` without a filename lands as text.
	req2, _ := http.NewRequest("POST", ts.URL+"/api/items", strings.NewReader("plain note"))
	req2.Header.Set("Content-Type", "text/plain")
	res2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	item2 := decode[itemsResponse](t, res2).Items[0]
	if item2.Kind != "text" || item2.Text != "plain note" {
		t.Errorf("item = %+v, want a text item", item2)
	}
}

func TestMultipartCarriesRoomAndDevice(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := uploadFile(t, ts, "a.txt", "text/plain", "hi",
		"room", "Work-Room", "from", "desktop", "text", "note alongside the file")
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("upload = %d", res.StatusCode)
	}
	res.Body.Close()

	listed := decode[itemsResponse](t, mustGet(t, ts, "/api/items?room=work-room"))
	if len(listed.Items) != 2 {
		t.Fatalf("room work-room holds %d items, want 2 (the note and the file)", len(listed.Items))
	}
	for _, it := range listed.Items {
		if it.From != "desktop" {
			t.Errorf("From = %q, want desktop", it.From)
		}
	}
}

func TestRoomsAreIsolatedAndNormalized(t *testing.T) {
	ts, _ := testServer(t, nil)
	postJSON(t, ts, "/api/items?room=alpha", map[string]string{"text": "a"}).Body.Close()
	postJSON(t, ts, "/api/items?room=beta", map[string]string{"text": "b"}).Body.Close()
	// Uppercase and an invalid name both resolve elsewhere.
	postJSON(t, ts, "/api/items?room=ALPHA", map[string]string{"text": "a2"}).Body.Close()
	postJSON(t, ts, "/api/items?room=%20%21%21", map[string]string{"text": "fallback"}).Body.Close()

	if got := len(decode[itemsResponse](t, mustGet(t, ts, "/api/items?room=alpha")).Items); got != 2 {
		t.Errorf("room alpha holds %d items, want 2", got)
	}
	if got := len(decode[itemsResponse](t, mustGet(t, ts, "/api/items?room=beta")).Items); got != 1 {
		t.Errorf("room beta holds %d items, want 1", got)
	}
	if got := len(decode[itemsResponse](t, mustGet(t, ts, "/api/items?room=main")).Items); got != 1 {
		t.Errorf("invalid room name did not fall back to main")
	}
}

func TestDeleteAndPin(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := postJSON(t, ts, "/api/items", map[string]string{"text": "pin me"})
	id := decode[itemsResponse](t, res).Items[0].ID

	pinRes := postJSON(t, ts, "/api/items/"+id+"/pin", map[string]bool{"pinned": true})
	pinned := decode[struct {
		Pinned bool `json:"pinned"`
	}](t, pinRes)
	if !pinned.Pinned {
		t.Error("pin request did not pin the item")
	}

	// Clearing must leave the pinned item alone.
	clear := postJSON(t, ts, "/api/rooms/main/clear", nil)
	removed := decode[struct {
		Removed int `json:"removed"`
	}](t, clear)
	if removed.Removed != 0 {
		t.Errorf("clear removed %d items, want 0 (only pinned present)", removed.Removed)
	}

	req, _ := http.NewRequest("DELETE", ts.URL+"/api/items/"+id, nil)
	del, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	del.Body.Close()
	if del.StatusCode != http.StatusOK {
		t.Fatalf("DELETE = %d, want 200", del.StatusCode)
	}
	if got := len(decode[itemsResponse](t, mustGet(t, ts, "/api/items")).Items); got != 0 {
		t.Errorf("%d items left after delete, want 0", got)
	}
}

func TestZipContainsEveryItem(t *testing.T) {
	ts, _ := testServer(t, nil)
	postJSON(t, ts, "/api/items", map[string]string{"text": "a note"}).Body.Close()
	uploadFile(t, ts, "one.bin", "application/octet-stream", "111").Body.Close()
	uploadFile(t, ts, "one.bin", "application/octet-stream", "222").Body.Close()

	res := mustGet(t, ts, "/api/rooms/main/zip")
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	if len(zr.File) != 3 {
		t.Fatalf("zip holds %d entries, want 3", len(zr.File))
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		if names[f.Name] {
			t.Errorf("duplicate entry %q in the archive", f.Name)
		}
		names[f.Name] = true
	}
}

func TestZipOnEmptyRoom(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := mustGet(t, ts, "/api/rooms/main/zip")
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("zip of an empty room = %d, want 404", res.StatusCode)
	}
}

func TestEventStreamPushesNewItems(t *testing.T) {
	ts, _ := testServer(t, nil)

	req, _ := http.NewRequest("GET", ts.URL+"/api/events?room=live", nil)
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("open event stream: %v", err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	frames := make(chan string, 4)
	go func() {
		scanner := bufio.NewScanner(res.Body)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			if payload, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				frames <- payload
			}
		}
	}()

	// The first frame is the snapshot handed to the new subscriber.
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("no initial state frame")
	}

	postJSON(t, ts, "/api/items?room=live", map[string]string{"text": "pushed"}).Body.Close()

	select {
	case payload := <-frames:
		var state itemsResponse
		if err := json.Unmarshal([]byte(payload), &state); err != nil {
			t.Fatalf("bad event payload: %v", err)
		}
		if len(state.Items) != 1 || state.Items[0].Text != "pushed" {
			t.Errorf("event carried %+v, want the new item", state.Items)
		}
		if state.Online != 1 {
			t.Errorf("Online = %d, want 1", state.Online)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("new item was not pushed to the event stream")
	}
}

func TestAuthGatesTheAPI(t *testing.T) {
	ts, _ := testServer(t, &config.Config{Password: "s3cret"})

	res := mustGet(t, ts, "/api/items")
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET = %d, want 401", res.StatusCode)
	}

	cfg := decode[map[string]any](t, mustGet(t, ts, "/api/config"))
	if cfg["authRequired"] != true || cfg["authenticated"] != false {
		t.Errorf("/api/config = %v, want authRequired true / authenticated false", cfg)
	}

	// The password also works as a header, which is what scripts use.
	req, _ := http.NewRequest("GET", ts.URL+"/api/items", nil)
	req.Header.Set("X-Auth-Password", "s3cret")
	withHeader, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	withHeader.Body.Close()
	if withHeader.StatusCode != http.StatusOK {
		t.Errorf("X-Auth-Password request = %d, want 200", withHeader.StatusCode)
	}

	bearer, _ := http.NewRequest("GET", ts.URL+"/api/items", nil)
	bearer.Header.Set("Authorization", "Bearer s3cret")
	withBearer, err := ts.Client().Do(bearer)
	if err != nil {
		t.Fatal(err)
	}
	withBearer.Body.Close()
	if withBearer.StatusCode != http.StatusOK {
		t.Errorf("bearer request = %d, want 200", withBearer.StatusCode)
	}
}

func TestLoginFlowSetsSession(t *testing.T) {
	ts, _ := testServer(t, &config.Config{Password: "s3cret"})
	client := ts.Client()
	client.Jar = newJar(t)

	bad := postJSON(t, ts, "/api/login", map[string]string{"password": "wrong"})
	bad.Body.Close()
	if bad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("login with a wrong password = %d, want 401", bad.StatusCode)
	}

	ok := postJSON(t, ts, "/api/login", map[string]string{"password": "s3cret"})
	ok.Body.Close()
	if ok.StatusCode != http.StatusOK {
		t.Fatalf("login = %d, want 200", ok.StatusCode)
	}

	res := mustGet(t, ts, "/api/items")
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("request with a session cookie = %d, want 200", res.StatusCode)
	}
}

func TestShareLinkTokenUnlocksTheUI(t *testing.T) {
	ts, _ := testServer(t, &config.Config{Password: "s3cret"})

	req, _ := http.NewRequest("GET", ts.URL+"/api/share?room=main&token=true", nil)
	req.Header.Set("X-Auth-Password", "s3cret")
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	share := decode[struct {
		URLs []string `json:"urls"`
	}](t, res)
	if len(share.URLs) == 0 {
		t.Fatal("no share URLs returned")
	}
	_, query, ok := strings.Cut(share.URLs[0], "?token=")
	if !ok {
		t.Fatalf("share URL %q carries no token", share.URLs[0])
	}

	// Opening the UI with that token must hand out a session cookie.
	client := *ts.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	page, err := client.Get(ts.URL + "/r/main?token=" + query)
	if err != nil {
		t.Fatal(err)
	}
	page.Body.Close()
	if page.StatusCode != http.StatusSeeOther {
		t.Errorf("token URL = %d, want a redirect that strips the token", page.StatusCode)
	}
	var found bool
	for _, c := range page.Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			found = true
		}
	}
	if !found {
		t.Error("no session cookie was issued for a valid share token")
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	ts, _ := testServer(t, &config.Config{Password: "s3cret"})
	var got429 bool
	for i := 0; i < 20; i++ {
		res := postJSON(t, ts, "/api/login", map[string]string{"password": "guess"})
		res.Body.Close()
		if res.StatusCode == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Error("brute-forcing the password was never rate limited")
	}
}

func TestUIIsServedForRoomPaths(t *testing.T) {
	ts, _ := testServer(t, nil)
	for _, path := range []string{"/", "/r/main", "/r/anything"} {
		res := mustGet(t, ts, path)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, res.StatusCode)
		}
		if !bytes.Contains(body, []byte("localBuffer")) {
			t.Errorf("GET %s did not return the UI", path)
		}
		if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
			t.Errorf("GET %s missing CSP, got %q", path, csp)
		}
	}
}

func TestHealthEndpoint(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := mustGet(t, ts, "/healthz")
	health := decode[map[string]any](t, res)
	if health["status"] != "ok" {
		t.Errorf("/healthz = %v", health)
	}
}

func TestQRCodeRendersPNG(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := mustGet(t, ts, "/api/qr?text=http://example.test/r/main")
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.Header.Get("Content-Type") != "image/png" {
		t.Errorf("Content-Type = %q", res.Header.Get("Content-Type"))
	}
	if !bytes.HasPrefix(body, []byte("\x89PNG")) {
		t.Error("response is not a PNG")
	}

	empty := mustGet(t, ts, "/api/qr")
	empty.Body.Close()
	if empty.StatusCode != http.StatusBadRequest {
		t.Errorf("/api/qr without text = %d, want 400", empty.StatusCode)
	}
}

func TestUnknownItemIs404(t *testing.T) {
	ts, _ := testServer(t, nil)
	res := mustGet(t, ts, "/api/items/does-not-exist/raw")
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown item = %d, want 404", res.StatusCode)
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"report.pdf":            "report.pdf",
		"../../etc/passwd":      "passwd",
		`C:\Users\me\secret.md`: "secret.md",
		"  spaced.txt  ":        "spaced.txt",
		"...":                   "file",
		"":                      "",
		"with\nnewline.txt":     "withnewline.txt",
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sanitizeFilename(strings.Repeat("a", 300) + ".txt"); len(got) > 180 {
		t.Errorf("long name was not shortened: %d chars", len(got))
	}
}

func TestNormalizeRoom(t *testing.T) {
	cases := map[string]string{
		"main": "main", "Work": "work", "": "main", "  ": "main",
		"a b": "main", "../etc": "main", "team-1_x": "team-1_x",
		strings.Repeat("x", 60): "main",
	}
	for in, want := range cases {
		if got := normalizeRoom(in); got != want {
			t.Errorf("normalizeRoom(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDetectMIME(t *testing.T) {
	if got := detectMIME("", "photo.png"); got != "image/png" {
		t.Errorf("detectMIME by extension = %q, want image/png", got)
	}
	if got := detectMIME("image/jpeg", "x.bin"); got != "image/jpeg" {
		t.Errorf("declared type was not honoured: %q", got)
	}
	if got := detectMIME("application/octet-stream", "notes.md"); !strings.HasPrefix(got, "text/markdown") {
		t.Errorf("octet-stream should fall back to the extension, got %q", got)
	}
	if got := detectMIME("", "mystery"); got != "application/octet-stream" {
		t.Errorf("unknown file = %q, want application/octet-stream", got)
	}
}

// --- helpers ---------------------------------------------------------------

func mustGet(t *testing.T, ts *httptest.Server, path string) *http.Response {
	t.Helper()
	res, err := ts.Client().Get(ts.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return res
}

// uploadFile posts one multipart file. fields are extra form values given as
// key/value pairs; they are written before the file, which is the order the
// streaming parser expects.
func uploadFile(t *testing.T, ts *httptest.Server, name, ctype, content string, fields ...string) *http.Response {
	t.Helper()
	if len(fields)%2 != 0 {
		t.Fatalf("uploadFile: %d field arguments, want pairs", len(fields))
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i := 0; i < len(fields); i += 2 {
		mw.WriteField(fields[i], fields[i+1])
	}

	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition",
		mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": name}))
	if ctype != "" {
		hdr.Set("Content-Type", ctype)
	}
	part, err := mw.CreatePart(hdr)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(part, content)
	mw.Close()

	req, _ := http.NewRequest("POST", ts.URL+"/api/items", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	return res
}

func newJar(t *testing.T) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return jar
}
