package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"net/http/httptest"

	"github.com/LeoHChen/homebackup/internal/catalog"
	"github.com/LeoHChen/homebackup/internal/web"
)

type catalogShare = catalog.Share

func newTestServerWithUI(t *testing.T) string {
	t.Helper()
	s := &Server{Version: "test", Tokens: StaticTokens{"secret"}, UI: web.Handler("test"), Status: func() Status { return Status{} }}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestShareAlbum(t *testing.T) {
	e := newDevEnv(t)
	up := func(path string) FileJSON {
		t.Helper()
		_, body := e.upload(t, "admin", map[string]any{"source": "iphone", "itemId": path, "path": path}, []byte("content of "+path))
		return decode[FileJSON](t, body)
	}
	a, b, private := up("2026/07/a.jpg"), up("2026/07/clip.mov"), up("2026/07/private.jpg")
	guest := func(method, path, cookie string, body any) (*http.Response, []byte) {
		t.Helper()
		var hdr map[string]string
		if cookie != "" {
			hdr = map[string]string{"Cookie": cookie}
		}
		if body != nil {
			return e.req(t, method, path, "", jsonBody(body), hdr)
		}
		return e.req(t, method, path, "", nil, hdr)
	}

	// Only the owner makes shares.
	if resp, _ := e.req(t, "POST", "/api/v1/shares", "", jsonBody(map[string]any{"fileIds": []string{a.ID}}), nil); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated create = %d", resp.StatusCode)
	}
	for name, bad := range map[string]map[string]any{
		"no files":     {"fileIds": []string{}},
		"unknown file": {"fileIds": []string{"999999"}},
		"short PIN":    {"fileIds": []string{a.ID}, "pin": "12"},
		"bad email":    {"fileIds": []string{a.ID}, "emails": []string{"not an address"}},
		// Without a verified login an address proves nothing, so it is refused rather than ignored.
		"emails without Access": {"fileIds": []string{a.ID}, "emails": []string{"ann@example.com"}},
		"past a year":           {"fileIds": []string{a.ID}, "expiresInHours": 24 * 400},
	} {
		if resp, body := e.req(t, "POST", "/api/v1/shares", "admin", jsonBody(bad), nil); resp.StatusCode != 400 {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}

	// An open share: anyone with the link sees exactly its files.
	resp, body := e.req(t, "POST", "/api/v1/shares", "admin", jsonBody(map[string]any{"title": "Trip", "fileIds": []string{a.ID, b.ID}}), nil)
	open := decode[ShareJSON](t, body)
	if resp.StatusCode != 201 || !open.Open || open.Items != 2 || open.HasPIN || !strings.HasSuffix(open.URL, "/s/"+open.ID) || len(open.ID) != 12 {
		t.Fatalf("create = %d %s", resp.StatusCode, body)
	}
	base := "/s/" + open.ID + "/api"
	resp, body = guest("GET", base+"/info", "", nil)
	var info struct {
		Title string
		Items []struct{ ID, Name, Media string }
	}
	if err := json.Unmarshal(body, &info); err != nil || resp.StatusCode != 200 || info.Title != "Trip" || len(info.Items) != 2 || info.Items[1].Media != "video" {
		t.Fatalf("info = %d %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "2026/07") || strings.Contains(string(body), "sha256") {
		t.Errorf("the guest view leaks paths or hashes: %s", body)
	}
	if resp.Header.Get("X-Robots-Tag") == "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("guest headers = %v", resp.Header)
	}
	// View only: a picture's original is refused, a video plays, and files outside the album do not exist.
	if resp, _ := guest("GET", base+"/items/"+a.ID+"/content", "", nil); resp.StatusCode != 403 {
		t.Errorf("picture content without download permission = %d", resp.StatusCode)
	}
	if resp, body := guest("GET", base+"/items/"+b.ID+"/content", "", nil); resp.StatusCode != 200 || string(body) != "content of 2026/07/clip.mov" {
		t.Errorf("video content = %d", resp.StatusCode)
	}
	for _, p := range []string{base + "/items/" + private.ID + "/content", base + "/items/" + private.ID + "/thumbnail", base + "/items/abc/content"} {
		if resp, _ := guest("GET", p, "", nil); resp.StatusCode != 404 {
			t.Errorf("%s = %d, want 404", p, resp.StatusCode)
		}
	}
	// The link gives no way into the rest of the API.
	if resp, _ := guest("GET", "/api/v1/files/"+private.ID+"/content", "", nil); resp.StatusCode != 401 {
		t.Errorf("API without a device token = %d", resp.StatusCode)
	}
	if resp, _ := guest("GET", "/s/doesnotexist1/api/info", "", nil); resp.StatusCode != 404 {
		t.Errorf("unknown share = %d", resp.StatusCode)
	}

	// PIN and download permission.
	_, body = e.req(t, "POST", "/api/v1/shares", "admin", jsonBody(map[string]any{"fileIds": []string{a.ID}, "pin": "4821", "allowDownload": true, "expiresInHours": 1}), nil)
	locked := decode[ShareJSON](t, body)
	lbase := "/s/" + locked.ID + "/api"
	if !locked.HasPIN || locked.ExpiresAt == nil || time.Until(*locked.ExpiresAt) > time.Hour {
		t.Fatalf("pin share = %s", body)
	}
	for _, p := range []string{lbase + "/info", lbase + "/items/" + a.ID + "/content", lbase + "/items/" + a.ID + "/thumbnail"} {
		if resp, body := guest("GET", p, "", nil); resp.StatusCode != 401 || !strings.Contains(string(body), "pin_required") {
			t.Errorf("%s without PIN = %d %s", p, resp.StatusCode, body)
		}
	}
	if resp, body := guest("POST", lbase+"/unlock", "", map[string]string{"pin": "0000"}); resp.StatusCode != 401 || !strings.Contains(string(body), "wrong_pin") {
		t.Errorf("wrong PIN = %d %s", resp.StatusCode, body)
	}
	resp, _ = guest("POST", lbase+"/unlock", "", map[string]string{"pin": "4821"})
	if resp.StatusCode != 204 || len(resp.Cookies()) != 1 {
		t.Fatalf("unlock = %d", resp.StatusCode)
	}
	c := resp.Cookies()[0]
	if !c.HttpOnly || c.Path != "/s/"+locked.ID {
		t.Errorf("cookie = %+v", c)
	}
	cookie := c.Name + "=" + c.Value
	if resp, _ := guest("GET", lbase+"/info", cookie, nil); resp.StatusCode != 200 {
		t.Errorf("info after unlock = %d", resp.StatusCode)
	}
	if resp, body := guest("GET", lbase+"/items/"+a.ID+"/content?download=1", cookie, nil); resp.StatusCode != 200 || string(body) != "content of 2026/07/a.jpg" ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "a.jpg") {
		t.Errorf("download = %d", resp.StatusCode)
	}
	// The cookie of one share opens no other, and a made-up one opens nothing.
	_, body = e.req(t, "POST", "/api/v1/shares", "admin", jsonBody(map[string]any{"fileIds": []string{private.ID}, "pin": "9999"}), nil)
	other := decode[ShareJSON](t, body)
	for _, forged := range []string{"hbs_" + other.ID + "=" + c.Value, "hbs_" + other.ID + "=99999999999.abcd"} {
		if resp, _ := guest("GET", "/s/"+other.ID+"/api/info", forged, nil); resp.StatusCode != 401 {
			t.Errorf("forged cookie %q = %d", forged, resp.StatusCode)
		}
	}
	// Five wrong PINs lock the share for a while, even for the right PIN.
	for range 5 {
		guest("POST", "/s/"+other.ID+"/api/unlock", "", map[string]string{"pin": "1111"})
	}
	if resp, _ := guest("POST", "/s/"+other.ID+"/api/unlock", "", map[string]string{"pin": "9999"}); resp.StatusCode != 429 {
		t.Errorf("after five wrong PINs = %d, want 429", resp.StatusCode)
	}

	// The owner sees the shares, who looked, and can turn one off.
	resp, body = e.req(t, "GET", "/api/v1/shares", "admin", nil, nil)
	var list struct{ Shares []ShareJSON }
	if err := json.Unmarshal(body, &list); err != nil || resp.StatusCode != 200 || len(list.Shares) != 3 {
		t.Fatalf("list = %d %s", resp.StatusCode, body)
	}
	_, body = e.req(t, "GET", "/api/v1/shares/"+open.ID, "admin", nil, nil)
	var detail struct {
		Share ShareJSON
		Items []FileJSON
		Views []map[string]any
	}
	if err := json.Unmarshal(body, &detail); err != nil || detail.Share.Views != 1 || len(detail.Views) != 1 || len(detail.Items) != 2 {
		t.Errorf("detail = %s", body)
	}
	if resp, _ := e.req(t, "DELETE", "/api/v1/shares/"+open.ID, "admin", nil, nil); resp.StatusCode != 204 {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if resp, body := guest("GET", base+"/info", "", nil); resp.StatusCode != 410 || !strings.Contains(string(body), "closed") {
		t.Errorf("revoked share = %d %s", resp.StatusCode, body)
	}
	if resp, _ := guest("GET", base+"/items/"+b.ID+"/content", "", nil); resp.StatusCode != 410 {
		t.Errorf("content of a revoked share = %d", resp.StatusCode)
	}
	// An expired share is closed too.
	if _, err := e.eng.Catalog.CreateShare(context.Background(), locked2(), "", []int64{1}, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	shares, _ := e.eng.Catalog.ListShares(context.Background())
	for _, sh := range shares {
		if sh.Title == "Old" {
			if resp, _ := guest("GET", "/s/"+sh.ID+"/api/info", "", nil); resp.StatusCode != 410 {
				t.Errorf("expired share = %d", resp.StatusCode)
			}
		}
	}
}

func TestSharePageRouting(t *testing.T) {
	ts := newTestServerWithUI(t)
	for path, want := range map[string]string{
		"/s/AbCdEfGh2345":          "<title>Shared album</title>",
		"/s/_static/share.js":      "'/unlock'",
		"/s/_static/appearance.js": "hb.appearance",
		"/s/_static/icons.svg":     "<symbol",
		"/s/_static/style.css":     ".share-page",
		"/":                        "<title>HomeBackup</title>",
		"/s/":                      "404",
		"/s/AbCdEfGh2345/nothing":  "404",
	} {
		resp := get(t, ts+path, "")
		b, _ := io.ReadAll(resp.Body)
		n := len(b)
		if want == "404" {
			if resp.StatusCode != 404 {
				t.Errorf("%s = %d, want 404", path, resp.StatusCode)
			}
		} else if resp.StatusCode != 200 || !strings.Contains(string(b[:n]), want) {
			t.Errorf("%s = %d, body lacks %q", path, resp.StatusCode, want)
		}
	}
	if resp := get(t, ts+"/s/AbCdEfGh2345", ""); resp.Header.Get("X-Robots-Tag") == "" {
		t.Error("share pages should ask not to be indexed")
	}
}

func locked2() catalogShare {
	exp := time.Now().Add(-24 * time.Hour)
	return catalogShare{Title: "Old", ExpiresAt: &exp}
}
