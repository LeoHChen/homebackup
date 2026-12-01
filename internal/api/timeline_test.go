package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LeoHChen/homebackup/internal/search"
)

func TestTimelineAndFileInfo(t *testing.T) {
	e, idx := newSearchEnv(t)
	ctx := context.Background()
	put := func(source, path string, data string, extra map[string]any) FileJSON {
		t.Helper()
		create := map[string]any{"source": source, "path": path}
		for k, v := range extra {
			create[k] = v
		}
		code, body := e.upload(t, "admin", create, []byte(data))
		if code != 201 && code != 200 {
			t.Fatalf("upload %s = %d %s", path, code, body)
		}
		return decode[FileJSON](t, body)
	}
	photo := put("files", "Photos/2024/2024-05/IMG_0001.JPG", "photo one", nil)
	video := put("files", "Photos/2024/2024-05/IMG_0001.MOV", "the moving half", nil)
	saved := put("files", "Photos/2024/2024-05/IMG_0002.JPG", "saved from a message", nil)
	put("files", "Copies/first.jpg", "photo one", nil)
	shot := put("files", "Screenshot 2023-03-04 at 10.11.12.png", "a screenshot", nil)
	put("files", "Photos/2024/2024-05/notes.txt", "not a picture", nil)
	put("files", "Photos/.thumbs/IMG_0001.JPG", "an app's own copy", nil)
	phone := put("iphone", "2025/01/IMG_9.HEIC", "from the phone", map[string]any{"itemId": "p9", "created": "2025-01-02T20:00:00Z"})

	look := make([]byte, 16*16+8*8*3)
	for i := range look {
		look[i] = byte(i)
	}
	if err := idx.SetMeta(ctx, photo.SHA256, search.Meta{
		Taken: time.Date(2024, 5, 14, 10, 22, 33, 0, time.UTC), HasZone: true, ZoneMin: -420, HasGPS: true, Lat: 37.5, Lon: -122.25,
		Make: "Apple", Model: "iPhone 15 Pro", Width: 3024, Height: 4032, Look: look,
	}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Put(ctx, search.Entry{SHA256: photo.SHA256, Labels: search.Labels{Caption: "A dog on a beach.", Tags: []string{"dog"}, Kind: "photo"}, IndexedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	if resp, _ := e.req(t, "GET", "/api/v1/timeline", "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("unauthenticated = %d", resp.StatusCode)
	}
	_, b := e.req(t, "GET", "/api/v1/timeline", "admin", nil, nil)
	tl := decode[struct {
		Total    int
		Pictures int
		Months   []struct {
			Month string
			Count int
		}
	}](t, b)
	// The newest month first. The video goes with its photo, the copy with
	// its original, and the text file and the hidden folder are left out.
	if tl.Total != 4 || tl.Pictures != 4 || len(tl.Months) != 3 || tl.Months[0].Month != "2025-01" || tl.Months[1].Month != "2024-05" ||
		tl.Months[1].Count != 2 || tl.Months[2].Month != "2023-03" {
		t.Fatalf("timeline = %s", b)
	}
	_, b = e.req(t, "GET", "/api/v1/timeline/2024-05", "admin", nil, nil)
	month := decode[struct{ Items []TimelineItemJSON }](t, b)
	if len(month.Items) != 2 || month.Items[0].ID != photo.ID || !month.Items[0].Live || month.Items[0].Taken != "2024-05-14T10:22:33" ||
		len(month.Items[0].Placeholder) != 64 || month.Items[1].ID != saved.ID || month.Items[1].Taken != "2024-05-14T10:22:33" || month.Items[1].Live {
		t.Fatalf("month = %s", b)
	}
	if _, b := e.req(t, "GET", "/api/v1/timeline/1999-01", "admin", nil, nil); !strings.Contains(string(b), `"items":[]`) {
		t.Errorf("empty month = %s", b)
	}

	info := func(id string) FileInfoJSON {
		t.Helper()
		resp, b := e.req(t, "GET", "/api/v1/files/"+id+"/info", "admin", nil, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("info %s = %d %s", id, resp.StatusCode, b)
		}
		return decode[FileInfoJSON](t, b)
	}
	in := info(photo.ID)
	if in.Taken != "2024-05-14T10:22:33" || in.DateFrom != "file" || in.Zone != "-07:00" || in.Camera != "Apple iPhone 15 Pro" || in.Width != 3024 ||
		in.Lat == nil || *in.Lat != 37.5 || in.Live == nil || in.Live.ID != video.ID || in.Copies != 2 || in.Labels == nil || in.Labels.Caption != "A dog on a beach." {
		t.Errorf("info of the photo = %+v", in)
	}
	// Saved from a message, without a date of its own: taken with its neighbour.
	if in := info(saved.ID); in.DateFrom != "nearby" || in.Taken != "2024-05-14T10:22:33" || in.Labels != nil || in.Zone != "" {
		t.Errorf("info of the undated photo = %+v", in)
	}
	if in := info(shot.ID); in.DateFrom != "name" || in.Taken != "2023-03-04T10:11:12" {
		t.Errorf("info of the screenshot = %+v", in)
	}
	// What the phone reported, shown on this computer's clock.
	want := time.Date(2025, 1, 2, 20, 0, 0, 0, time.UTC).In(time.Local).Format("2006-01-02T15:04:05")
	if in := info(phone.ID); in.DateFrom != "source" || in.Taken != want {
		t.Errorf("info of the phone's photo = %+v, want taken %s", in, want)
	}
	// The video half answers with what is known about its photo.
	if in := info(video.ID); in.File.ID != video.ID || in.Taken != "2024-05-14T10:22:33" {
		t.Errorf("info of the Live Photo video = %+v", in)
	}

	// A search limited to a time, in order.
	_, b = e.req(t, "GET", "/api/v1/search?q=2024&sort=oldest", "admin", nil, nil)
	res := decode[struct {
		Mode       string
		Total      int
		Items      []SearchItemJSON
		Understood UnderstoodJSON
	}](t, b)
	if res.Mode != "browse" || len(res.Items) != 1 || res.Items[0].File.ID != photo.ID || res.Understood.When != "2024" || res.Understood.Sort != "oldest" || res.Understood.From != "2024-01-01" {
		t.Errorf("search 2024 = %s", b)
	}
	if resp, _ := e.req(t, "GET", "/api/v1/search?q=dog&sort=sideways", "admin", nil, nil); resp.StatusCode != 400 {
		t.Errorf("bad sort = %d", resp.StatusCode)
	}
}

// The media cookie stands for the device token on thumbnails and contents,
// and on nothing else.
func TestMediaCookie(t *testing.T) {
	e, _ := newSearchEnv(t)
	_, body := e.upload(t, "admin", map[string]any{"source": "files", "path": "clips/IMG_1.MOV"}, []byte("a short film"))
	f := decode[FileJSON](t, body)
	content := "/api/v1/files/" + f.ID + "/content"

	cookieFor := func(token string) string {
		t.Helper()
		resp, b := e.req(t, "POST", "/api/v1/session", token, nil, nil)
		if resp.StatusCode != 204 {
			t.Fatalf("session = %d %s", resp.StatusCode, b)
		}
		c := resp.Cookies()
		if len(c) != 1 || c[0].Name != "hb_media" || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Path != "/api/v1/files" {
			t.Fatalf("cookie = %+v", c)
		}
		return c[0].Name + "=" + c[0].Value
	}
	if resp, _ := e.req(t, "POST", "/api/v1/session", "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("session without a token = %d", resp.StatusCode)
	}
	if resp, _ := e.req(t, "GET", content, "", nil, nil); resp.StatusCode != 401 {
		t.Fatalf("content without anything = %d", resp.StatusCode)
	}
	admin := cookieFor("admin")
	resp, b := e.req(t, "GET", content+"?inline=1", "", nil, map[string]string{"Cookie": admin})
	if resp.StatusCode != 200 || string(b) != "a short film" || resp.Header.Get("Content-Disposition") != "inline" || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Errorf("content with the cookie = %d %q %v", resp.StatusCode, b, resp.Header)
	}
	if resp, _ := e.req(t, "GET", content, "admin", nil, nil); !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("a download is not an attachment: %v", resp.Header)
	}
	// Not for anything else, and not when changed.
	for _, p := range []string{"/api/v1/files?source=files", "/api/v1/files/" + f.ID, "/api/v1/status"} {
		if resp, _ := e.req(t, "GET", p, "", nil, map[string]string{"Cookie": admin}); resp.StatusCode != 401 {
			t.Errorf("%s with only the cookie = %d", p, resp.StatusCode)
		}
	}
	if resp, _ := e.req(t, "DELETE", "/api/v1/files/"+f.ID, "", nil, map[string]string{"Cookie": admin}); resp.StatusCode != 401 {
		t.Errorf("delete with only the cookie = %d", resp.StatusCode)
	}
	forged := admin[:len(admin)-1] + map[bool]string{true: "0", false: "1"}[admin[len(admin)-1] != '0']
	if resp, _ := e.req(t, "GET", content, "", nil, map[string]string{"Cookie": forged}); resp.StatusCode != 401 {
		t.Errorf("forged cookie = %d", resp.StatusCode)
	}
	longer := strings.Replace(admin, "=.", "=someone.", 1)
	if resp, _ := e.req(t, "GET", content, "", nil, map[string]string{"Cookie": longer}); resp.StatusCode != 401 {
		t.Errorf("cookie for another device = %d", resp.StatusCode)
	}

	// A device's cookie ends when the device is revoked.
	id, token := e.pairDevice(t, "Browser")
	mine := cookieFor(token)
	if resp, _ := e.req(t, "GET", content, "", nil, map[string]string{"Cookie": mine}); resp.StatusCode != 200 {
		t.Fatalf("content with a device's cookie = %d", resp.StatusCode)
	}
	if resp, _ := e.req(t, "DELETE", "/api/v1/devices/"+id, "admin", nil, nil); resp.StatusCode/100 != 2 {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if resp, _ := e.req(t, "GET", content, "", nil, map[string]string{"Cookie": mine}); resp.StatusCode != 401 {
		t.Fatalf("revoked device's cookie still works: %d", resp.StatusCode)
	}
}
