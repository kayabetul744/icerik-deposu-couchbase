// bench örnek içerik yükler, sonra aynı veriye farklı yollardan erişip süreleri karşılaştırır.
package main

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"slices"
	"time"

	"github.com/couchbase/gocb/v2"

	"github.com/kayabetul744/icerik-deposu-couchbase/internal/content"
	"github.com/kayabetul744/icerik-deposu-couchbase/internal/store"
)

const total, repeat = 100_000, 30

var tags = []string{"teknoloji", "yazılım", "uzay", "havacılık", "spor", "müzik", "sinema", "gezi", "bilim", "eğitim",
	"kitap", "yemek", "fotoğraf", "oyun", "tasarım", "robotik", "doğa", "tarih", "sanat", "sağlık"}

func main() {
	ctx := context.Background()
	s, err := store.Open(ctx, os.Getenv("COUCHBASE_URL"), os.Getenv("COUCHBASE_USER"), os.Getenv("COUCHBASE_PASSWORD"), os.Getenv("COUCHBASE_BUCKET"))
	check(err)
	exec(s, `CREATE PRIMARY INDEX IF NOT EXISTS ON contents`)
	exec(s, `DELETE FROM contents`)
	last := seed(s)

	// İndeksler yazmalara yetişene kadar bekle.
	_, err = s.Scope.Query(`SELECT COUNT(*) FROM contents USE INDEX (contents_by_tag) WHERE status = "published" AND ANY t IN tags SATISFIES t = "uzay" END`,
		&gocb.QueryOptions{ScanConsistency: gocb.QueryScanConsistencyRequestPlus, Timeout: 2 * time.Minute})
	check(err)

	params := map[string]any{"tag": "havacılık", "before": "g", "limit": 20}
	// created_at sıralaması bütün eşleşmeleri toplamayı gerektirir; indekssiz tasarımın hâli budur.
	scan := `SELECT RAW c FROM contents c USE INDEX (` + "`#primary`" + `)
		WHERE c.status = "published" AND ANY t IN c.tags SATISFIES t = $tag END AND META(c).id < $before
		ORDER BY c.created_at DESC LIMIT $limit`

	fmt.Printf("%d belge; tarama 5, diğerleri %d tekrarın ortancası\n\n", total, repeat)
	fmt.Println("| Erişim | Süre |")
	fmt.Println("|---|---:|")
	row("Etiket araması, birincil indeks taraması", 5, func() { query(s, scan, params) })
	row("Etiket araması, `contents_by_tag` indeksi", repeat, func() { query(s, store.ByTagQuery, params) })
	row("Tek belge, SQL++ `USE KEYS`", repeat, func() {
		query(s, `SELECT RAW c FROM contents c USE KEYS $id`, map[string]any{"id": last})
	})
	row("Tek belge, KV `Get`", repeat, func() {
		_, _, err := s.Get(ctx, last)
		check(err)
	})
}

func row(name string, n int, do func()) {
	do() // ilk çağrı sorgu planını hazırlar, ölçülmez
	d := make([]time.Duration, n)
	for i := range d {
		t := time.Now()
		do()
		d[i] = time.Since(t)
	}
	slices.Sort(d)
	fmt.Printf("| %s | %.2f ms |\n", name, float64(d[n/2].Microseconds())/1000)
}

func query(s *store.Store, q string, p map[string]any) {
	rows, err := s.Scope.Query(q, &gocb.QueryOptions{NamedParameters: p, Adhoc: false, Timeout: time.Minute})
	check(err)
	n := 0
	for rows.Next() {
		n++
	}
	check(rows.Err())
	if n == 0 {
		log.Fatal("sorgu sonuç döndürmedi")
	}
}

func exec(s *store.Store, q string) {
	rows, err := s.Scope.Query(q, &gocb.QueryOptions{Timeout: 2 * time.Minute, Adhoc: true})
	check(err)
	for rows.Next() {
	}
	check(rows.Err())
}

func seed(s *store.Store) (last string) {
	col := s.Scope.Collection("contents")
	start := time.Now().Add(-48 * time.Hour)
	for from := 0; from < total; from += 1000 {
		ops := make([]gocb.BulkOp, 0, 1000)
		for i := from; i < from+1000; i++ {
			at := start.Add(time.Duration(i) * 48 * time.Hour / total).UTC()
			c := content.Content{
				ID: content.NewID(at), Author: fmt.Sprintf("kullanici%d", rand.IntN(5000)),
				Text: fmt.Sprintf("Örnek içerik %d", i), Status: content.StatusPublished, Revision: 1, Media: []content.Media{},
				Tags:      []string{tags[min(rand.IntN(20), rand.IntN(20))], tags[rand.IntN(20)]},
				Reactions: map[string]int{"like": rand.IntN(50), "support": rand.IntN(10)}, CreatedAt: at, UpdatedAt: at,
			}
			check(c.Normalize())
			last = c.ID
			ops = append(ops, &gocb.UpsertOp{ID: c.ID, Value: c})
		}
		check(col.Do(ops, &gocb.BulkOpOptions{Timeout: 30 * time.Second}))
		for _, op := range ops {
			check(op.(*gocb.UpsertOp).Err)
		}
	}
	return last
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
