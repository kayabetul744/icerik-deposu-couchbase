package content

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNormalizeTags(t *testing.T) {
	c := Content{Text: " merhaba ", Tags: []string{"#IĞDIR", "ığdır", " ", "İzmir"}}
	if err := c.Normalize(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ığdır", "izmir"}; !slices.Equal(c.Tags, want) {
		t.Fatalf("etiketler %q, beklenen %q", c.Tags, want)
	}
	if c.Text != "merhaba" {
		t.Fatalf("metin kırpılmadı: %q", c.Text)
	}
}

func TestNormalizeRejects(t *testing.T) {
	for name, c := range map[string]Content{
		"boş metin":    {Text: "  "},
		"uzun metin":   {Text: strings.Repeat("ş", MaxText+1)},
		"çok etiket":   {Text: "a", Tags: strings.Split("a,b,c,d,e,f,g,h,i,j,k", ",")},
		"http medya":   {Text: "a", Media: []Media{{Kind: "image", URL: "http://ornek.test/a.png"}}},
		"bilinmez tür": {Text: "a", Media: []Media{{Kind: "exe", URL: "https://ornek.test/a"}}},
	} {
		if err := c.Normalize(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s kabul edildi: %v", name, err)
		}
	}
}

func TestNewIDSortsByTime(t *testing.T) {
	now := time.Now()
	if a, b := NewID(now), NewID(now.Add(time.Millisecond)); a >= b {
		t.Fatalf("%s, %s kimliğinden önce gelmeliydi", a, b)
	}
}
