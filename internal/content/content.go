// Package content içerik belgesinin biçimini ve kurallarını tanımlar.
package content

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxText, MaxTags, MaxMedia = 2000, 10, 4
	DraftTTL                   = 7 * 24 * time.Hour
)

var (
	ErrInvalid  = errors.New("geçersiz istek")
	ErrNotFound = errors.New("kayıt bulunamadı")
	ErrStale    = errors.New("içerik siz okuduktan sonra değişti")
)

const (
	StatusDraft     = "draft"
	StatusPublished = "published"
)

var ReactionKinds = []string{"like", "support", "celebrate"}

// Content tek belgedir. Birlikte okunan küçük parçalar (etiket, medya, sayaç) gömülüdür;
// sınırsız büyüyen yorumlar ve tepkiler ayrı koleksiyondadır.
type Content struct {
	ID     string   `json:"id"`
	Author string   `json:"author"`
	Text   string   `json:"text"`
	Tags   []string `json:"tags"`
	Media  []Media  `json:"media"`
	Status string   `json:"status"`
	// Revision yalnızca metin ya da etiket değişince artar. CAS ise her beğenide değişir;
	// düzenleme CAS'a bağlansaydı popüler bir içeriği yazarı düzenleyemezdi.
	Revision  int            `json:"revision"`
	Reactions map[string]int `json:"reactions"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// Media türe göre farklı alanlar taşıyabilir; boş alanlar belgeye yazılmaz.
type Media struct {
	Kind     string `json:"kind"` // image, video, link
	URL      string `json:"url"`
	Alt      string `json:"alt,omitempty"`
	Duration int    `json:"duration,omitempty"`
}

type Comment struct {
	ID        string    `json:"id"`
	ContentID string    `json:"content_id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type Trend struct {
	Tag       string `json:"tag"`
	Contents  int    `json:"contents"`
	Reactions int    `json:"reactions"`
}

// NewID zamana göre sıralanabilir bir kimlik üretir: ilk 12 hane milisaniye.
// Sayfalama bu sayede ek alan gerekmeden belge anahtarıyla yapılır.
func NewID(now time.Time) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%012x", now.UnixMilli()) + hex.EncodeToString(b[:])
}

func (c *Content) Normalize() error {
	c.Text = strings.TrimSpace(c.Text)
	if n := utf8.RuneCountInString(c.Text); n == 0 || n > MaxText {
		return fmt.Errorf("%w: metin 1-%d karakter olmalı", ErrInvalid, MaxText)
	}
	tags := []string{}
	for _, t := range c.Tags {
		t = strings.ToLowerSpecial(unicode.TurkishCase, strings.TrimPrefix(strings.TrimSpace(t), "#"))
		if t != "" && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	if len(tags) > MaxTags {
		return fmt.Errorf("%w: en fazla %d etiket eklenebilir", ErrInvalid, MaxTags)
	}
	c.Tags = tags
	if c.Media == nil {
		c.Media = []Media{}
	}
	if len(c.Media) > MaxMedia {
		return fmt.Errorf("%w: en fazla %d medya eklenebilir", ErrInvalid, MaxMedia)
	}
	for _, m := range c.Media {
		if !slices.Contains([]string{"image", "video", "link"}, m.Kind) || !strings.HasPrefix(m.URL, "https://") {
			return fmt.Errorf("%w: medya türü ya da https adresi hatalı", ErrInvalid)
		}
	}
	return nil
}
