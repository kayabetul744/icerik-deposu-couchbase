package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kayabetul744/icerik-deposu-couchbase/internal/content"
	"github.com/kayabetul744/icerik-deposu-couchbase/internal/httpapi"
	"github.com/kayabetul744/icerik-deposu-couchbase/internal/store"
)

var (
	base string
	st   *store.Store
)

func TestMain(m *testing.M) {
	if url := os.Getenv("COUCHBASE_URL"); url != "" {
		var err error
		st, err = store.Open(context.Background(), url, os.Getenv("COUCHBASE_USER"), os.Getenv("COUCHBASE_PASSWORD"), os.Getenv("COUCHBASE_BUCKET"))
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		srv := httptest.NewServer(httpapi.New(st, slog.New(slog.NewTextHandler(os.Stderr, nil))))
		base = srv.URL
	}
	os.Exit(m.Run())
}

func call(t *testing.T, method, path, user, body string, headers map[string]string, want int, out any) http.Header {
	t.Helper()
	if base == "" {
		t.Skip("COUCHBASE_URL yok: docker compose run --rm test")
	}
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	if user != "" {
		req.Header.Set("X-User", user)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if want != 0 && res.StatusCode != want {
		t.Fatalf("%s %s: durum %d, beklenen %d: %s", method, path, res.StatusCode, want, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
	return res.Header
}

func create(t *testing.T, body string) (content.Content, string) {
	t.Helper()
	var c content.Content
	h := call(t, "POST", "/v1/contents", "ada", body, nil, 201, &c)
	return c, h.Get("ETag")
}

func TestStaleEditIsRejected(t *testing.T) {
	c, _ := create(t, `{"text":"ilk"}`)
	path := "/v1/contents/" + c.ID
	call(t, "PATCH", path, "ada", `{"text":"x"}`, nil, 422, nil)
	call(t, "PATCH", path, "ada", `{"revision":1,"text":"ikinci"}`, nil, 200, nil)
	call(t, "PATCH", path, "ada", `{"revision":1,"text":"eski sekmeden"}`, nil, 409, nil)

	var got content.Content
	h := call(t, "GET", path, "", "", nil, 200, &got)
	if got.Text != "ikinci" || got.Revision != 2 {
		t.Fatalf("beklenmeyen içerik: %+v", got)
	}
	call(t, "GET", path, "", "", map[string]string{"If-None-Match": h.Get("ETag")}, 304, nil)
}

// Beğeni yağarken yazar içeriğini düzenleyebilmeli ve hiçbir beğeni kaybolmamalı.
func TestReactionsDoNotBlockEditing(t *testing.T) {
	c, _ := create(t, `{"text":"popüler"}`)
	path := "/v1/contents/" + c.ID
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call(t, "PUT", path+"/reaction", fmt.Sprintf("u%d", i), `{"kind":"like"}`, nil, 204, nil)
		}()
	}
	for rev := 1; rev <= 5; rev++ {
		call(t, "PATCH", path, "ada", fmt.Sprintf(`{"revision":%d,"text":"sürüm %d"}`, rev, rev+1), nil, 200, nil)
	}
	wg.Wait()
	var got content.Content
	call(t, "GET", path, "", "", nil, 200, &got)
	if got.Reactions["like"] != 30 || got.Text != "sürüm 6" {
		t.Fatalf("kayıp yazma: %+v", got)
	}
}

func TestConcurrentEditsHaveOneWinner(t *testing.T) {
	c, _ := create(t, `{"text":"ilk"}`)
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("PATCH", base+"/v1/contents/"+c.ID, strings.NewReader(fmt.Sprintf(`{"revision":1,"text":"yazan %d"}`, i)))
			req.Header.Set("X-User", "ada")
			if res, err := http.DefaultClient.Do(req); err == nil {
				res.Body.Close()
				if res.StatusCode == 200 {
					won.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d düzenleme kabul edildi, beklenen 1", won.Load())
	}
}

func TestReactionsCountOncePerUser(t *testing.T) {
	c, _ := create(t, `{"text":"tepki"}`)
	path := "/v1/contents/" + c.ID
	var wg sync.WaitGroup
	for i := range 20 { // 10 kullanıcı, her biri iki kez
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("PUT", base+path+"/reaction", strings.NewReader(`{"kind":"like"}`))
			req.Header.Set("X-User", fmt.Sprintf("u%d", i%10))
			if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != 204 {
				t.Errorf("tepki kaydedilemedi: %v %v", res, err)
			}
		}()
	}
	wg.Wait()
	call(t, "PUT", path+"/reaction", "u0", `{"kind":"support"}`, nil, 204, nil)
	var got content.Content
	call(t, "GET", path, "", "", nil, 200, &got)
	if got.Reactions["like"] != 9 || got.Reactions["support"] != 1 {
		t.Fatalf("sayaçlar yanlış: %v", got.Reactions)
	}
}

func TestDraftIsPrivateAndExpires(t *testing.T) {
	c, _ := create(t, `{"text":"taslak","draft":true}`)
	path := "/v1/contents/" + c.ID
	call(t, "GET", path, "can", "", nil, 404, nil)
	call(t, "GET", path, "ada", "", nil, 200, nil)
	call(t, "POST", path+"/publish", "can", "", nil, 404, nil)
	call(t, "PATCH", path, "ada", `{"revision":1,"text":"düzeltildi"}`, nil, 200, nil)

	if ttl := expiry(t, c.ID); ttl < 6*24*time.Hour {
		t.Fatalf("taslak düzenlenince süresi kaybolmamalıydı: %v", ttl)
	}
	call(t, "POST", path+"/publish", "ada", "", nil, 204, nil)
	call(t, "GET", path, "can", "", nil, 200, nil)
	if ttl := expiry(t, c.ID); ttl != 0 {
		t.Fatalf("yayınlanan içerik silinmemeli, kalan süre %v", ttl)
	}
	call(t, "PATCH", path, "can", `{"revision":2,"text":"x"}`, nil, 403, nil)
}

func expiry(t *testing.T, id string) time.Duration {
	t.Helper()
	var sec int64
	rows, err := st.Scope.Query(`SELECT RAW META(c).expiration FROM contents c USE KEYS "`+id+`"`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rows.One(&sec); err != nil {
		t.Fatal(err)
	}
	if sec == 0 {
		return 0
	}
	return time.Until(time.Unix(sec, 0))
}

func TestTagPagesAndTrends(t *testing.T) {
	tag := "etiket" + content.NewID(time.Now())
	for i := range 25 {
		create(t, fmt.Sprintf(`{"text":"%d","tags":["%s"]}`, i, tag))
	}
	create(t, fmt.Sprintf(`{"text":"gizli","tags":["%s"],"draft":true}`, tag))

	type page struct {
		Data []content.Content `json:"data"`
		Next *string           `json:"next_cursor"`
	}
	// İndeks yazmadan birkaç milisaniye sonra güncellenir; ilk sayfa dolana kadar beklenir.
	seen := map[string]bool{}
	for range 50 {
		seen = map[string]bool{}
		for cursor := ""; ; {
			var p page
			call(t, "GET", "/v1/tags/"+tag+"/contents?cursor="+cursor, "", "", nil, 200, &p)
			for _, c := range p.Data {
				if seen[c.ID] || c.Status != "published" {
					t.Fatalf("tekrar ya da taslak geldi: %+v", c)
				}
				seen[c.ID] = true
			}
			if p.Next == nil {
				break
			}
			cursor = *p.Next
		}
		if len(seen) == 25 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(seen) != 25 {
		t.Fatalf("%d içerik geldi, beklenen 25", len(seen))
	}
	trends, err := st.Trends(context.Background(), time.Now().Add(-time.Hour), 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range trends {
		if x.Tag == tag {
			if x.Contents != 25 || x.Reactions != 0 {
				t.Fatalf("gündem yanlış: %+v", x)
			}
			return
		}
	}
	t.Fatal("etiket gündemde yok")
}

func TestCommentIsVisibleImmediately(t *testing.T) {
	c, _ := create(t, `{"text":"yorumlu"}`)
	path := "/v1/contents/" + c.ID + "/comments"
	for i := range 5 {
		call(t, "POST", path, "can", fmt.Sprintf(`{"text":"yorum %d"}`, i), nil, 201, nil)
		var p struct{ Data []content.Comment }
		call(t, "GET", path, "", "", nil, 200, &p)
		if len(p.Data) != i+1 {
			t.Fatalf("yazılan yorum hemen görünmedi: %d", len(p.Data))
		}
	}
	call(t, "POST", "/v1/contents/yok/comments", "can", `{"text":"a"}`, nil, 404, nil)
}
