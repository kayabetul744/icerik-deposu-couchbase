// Package httpapi HTTP isteğini içerik deposuna bağlar.
package httpapi

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/couchbase/gocb/v2"

	"github.com/kayabetul744/icerik-deposu-couchbase/internal/content"
	"github.com/kayabetul744/icerik-deposu-couchbase/internal/store"
)

//go:embed openapi.yaml
var openapi []byte

//go:embed docs.html
var docs []byte

type api struct {
	store *store.Store
	log   *slog.Logger
}

// handler hata döndürebilen bir HTTP işlevidir; hataların HTTP karşılığı tek yerde verilir.
type handler func(http.ResponseWriter, *http.Request) error

func New(s *store.Store, log *slog.Logger) http.Handler {
	a := &api{s, log}
	mux := http.NewServeMux()
	for pattern, h := range map[string]handler{
		"POST /v1/contents":               a.create,
		"GET /v1/contents/{id}":           a.get,
		"PATCH /v1/contents/{id}":         a.edit,
		"POST /v1/contents/{id}/publish":  a.publish,
		"PUT /v1/contents/{id}/reaction":  a.react,
		"POST /v1/contents/{id}/comments": a.comment,
		"GET /v1/contents/{id}/comments":  a.comments,
		"GET /v1/tags/{tag}/contents":     a.byTag,
		"GET /v1/trends":                  a.trends,
	} {
		mux.HandleFunc(pattern, a.wrap(h))
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /openapi.yaml", static("application/yaml", openapi))
	mux.HandleFunc("GET /docs", static("text/html; charset=utf-8", docs))
	return mux
}

func static(contentType string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	}
}

type httpError struct {
	status  int
	message string
}

func (e httpError) Error() string { return e.message }

func (a *api) wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		var he httpError
		status, message := http.StatusInternalServerError, "beklenmeyen hata"
		switch {
		case errors.As(err, &he):
			status, message = he.status, he.message
		case errors.Is(err, content.ErrInvalid):
			status, message = http.StatusUnprocessableEntity, err.Error()
		case errors.Is(err, content.ErrNotFound):
			status, message = http.StatusNotFound, err.Error()
		case errors.Is(err, content.ErrStale):
			status, message = http.StatusConflict, err.Error()
		default:
			a.log.Error("istek tamamlanamadı", "yol", r.URL.Path, "hata", err)
		}
		write(w, status, map[string]string{"error": message})
	}
}

// user: kimlik doğrulama API geçidinin işidir, servis başlığı ondan alır.
func user(r *http.Request) (string, error) {
	u := r.Header.Get("X-User")
	if u == "" || len(u) > 64 || strings.Contains(u, "::") {
		return "", httpError{http.StatusUnauthorized, "X-User başlığı gerekli"}
	}
	return u, nil
}

func decode(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return httpError{http.StatusBadRequest, "gövde geçerli JSON değil ya da bilinmeyen alan içeriyor"}
	}
	return nil
}

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func etag(cas gocb.Cas) string { return `"` + strconv.FormatUint(uint64(cas), 16) + `"` }

func (a *api) create(w http.ResponseWriter, r *http.Request) error {
	author, err := user(r)
	if err != nil {
		return err
	}
	var in struct {
		Text  string          `json:"text"`
		Tags  []string        `json:"tags"`
		Media []content.Media `json:"media"`
		Draft bool            `json:"draft"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	now := time.Now().UTC()
	c := content.Content{
		ID: content.NewID(now), Author: author, Text: in.Text, Tags: in.Tags, Media: in.Media,
		Status: content.StatusPublished, Revision: 1, Reactions: map[string]int{}, CreatedAt: now, UpdatedAt: now,
	}
	if in.Draft {
		c.Status = content.StatusDraft
	}
	if err := c.Normalize(); err != nil {
		return err
	}
	cas, err := a.store.Create(r.Context(), c)
	if err != nil {
		return err
	}
	w.Header().Set("ETag", etag(cas))
	w.Header().Set("Location", "/v1/contents/"+c.ID)
	write(w, http.StatusCreated, c)
	return nil
}

// visible taslağı yazarından başkasına göstermez; varlığını da belli etmez.
func (a *api) visible(r *http.Request) (content.Content, gocb.Cas, error) {
	c, cas, err := a.store.Get(r.Context(), r.PathValue("id"))
	if err == nil && c.Status == content.StatusDraft && c.Author != r.Header.Get("X-User") {
		err = content.ErrNotFound
	}
	return c, cas, err
}

func (a *api) owned(r *http.Request) (content.Content, gocb.Cas, error) {
	u, err := user(r)
	if err != nil {
		return content.Content{}, 0, err
	}
	c, cas, err := a.visible(r)
	if err == nil && c.Author != u {
		err = httpError{http.StatusForbidden, "yalnızca yazarı değiştirebilir"}
	}
	return c, cas, err
}

func (a *api) get(w http.ResponseWriter, r *http.Request) error {
	c, cas, err := a.visible(r)
	if err != nil {
		return err
	}
	w.Header().Set("ETag", etag(cas))
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == etag(cas) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	write(w, http.StatusOK, c)
	return nil
}

func (a *api) edit(w http.ResponseWriter, r *http.Request) error {
	c, _, err := a.owned(r)
	if err != nil {
		return err
	}
	var in struct {
		Revision int       `json:"revision"`
		Text     *string   `json:"text"`
		Tags     *[]string `json:"tags"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if in.Revision < 1 {
		return fmt.Errorf("%w: düzenlenen sürüm (revision) gerekli", content.ErrInvalid)
	}
	c, err = a.store.Edit(r.Context(), c.ID, in.Revision, func(c *content.Content) error {
		if in.Text != nil {
			c.Text = *in.Text
		}
		if in.Tags != nil {
			c.Tags = *in.Tags
		}
		return c.Normalize()
	})
	if err != nil {
		return err
	}
	write(w, http.StatusOK, c)
	return nil
}

func (a *api) publish(w http.ResponseWriter, r *http.Request) error {
	c, _, err := a.owned(r)
	if err != nil {
		return err
	}
	cas, err := a.store.Publish(r.Context(), c.ID)
	if err != nil {
		return err
	}
	w.Header().Set("ETag", etag(cas))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) react(w http.ResponseWriter, r *http.Request) error {
	u, err := user(r)
	if err != nil {
		return err
	}
	var in struct {
		Kind string `json:"kind"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if !slices.Contains(content.ReactionKinds, in.Kind) {
		return fmt.Errorf("%w: tepki şunlardan biri olmalı: %s", content.ErrInvalid, strings.Join(content.ReactionKinds, ", "))
	}
	if err := a.store.React(r.Context(), r.PathValue("id"), u, in.Kind); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *api) comment(w http.ResponseWriter, r *http.Request) error {
	u, err := user(r)
	if err != nil {
		return err
	}
	if _, _, err := a.visible(r); err != nil {
		return err
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	in.Text = strings.TrimSpace(in.Text)
	if n := utf8.RuneCountInString(in.Text); n == 0 || n > 500 {
		return fmt.Errorf("%w: yorum 1-500 karakter olmalı", content.ErrInvalid)
	}
	now := time.Now().UTC()
	c := content.Comment{ID: content.NewID(now), ContentID: r.PathValue("id"), Author: u, Text: in.Text, CreatedAt: now}
	if err := a.store.AddComment(r.Context(), c); err != nil {
		return err
	}
	write(w, http.StatusCreated, c)
	return nil
}

const pageSize = 20

func (a *api) comments(w http.ResponseWriter, r *http.Request) error {
	if _, _, err := a.visible(r); err != nil {
		return err
	}
	list, err := a.store.Comments(r.Context(), r.PathValue("id"), r.URL.Query().Get("cursor"), pageSize)
	if err != nil {
		return err
	}
	next := ""
	if len(list) == pageSize {
		next = list[pageSize-1].ID
	}
	writePage(w, list, next)
	return nil
}

func (a *api) byTag(w http.ResponseWriter, r *http.Request) error {
	before := r.URL.Query().Get("cursor")
	if before == "" {
		before = "g" // onaltılık kimliklerin hepsinden büyük
	}
	tag := strings.ToLowerSpecial(unicode.TurkishCase, r.PathValue("tag"))
	list, err := a.store.ByTag(r.Context(), tag, before, pageSize)
	if err != nil {
		return err
	}
	next := ""
	if len(list) == pageSize {
		next = list[pageSize-1].ID
	}
	writePage(w, list, next)
	return nil
}

func (a *api) trends(w http.ResponseWriter, r *http.Request) error {
	hours := 24
	if q := r.URL.Query().Get("hours"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 168 {
			return fmt.Errorf("%w: hours 1-168 arasında olmalı", content.ErrInvalid)
		}
		hours = n
	}
	list, err := a.store.Trends(r.Context(), time.Now().Add(-time.Duration(hours)*time.Hour), 10)
	if err != nil {
		return err
	}
	write(w, http.StatusOK, map[string]any{"data": list})
	return nil
}

func writePage(w http.ResponseWriter, data any, next string) {
	out := map[string]any{"data": data, "next_cursor": nil}
	if next != "" {
		out["next_cursor"] = next
	}
	write(w, http.StatusOK, out)
}
