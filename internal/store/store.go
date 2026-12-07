// Package store içerik belgelerini Couchbase'te saklar.
//
// Kimliği bilinen belge KV servisinden okunur; SQL++ yalnızca arama ve özet içindir.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/couchbase/gocb/v2"

	"github.com/kayabetul744/icerik-deposu-couchbase/internal/content"
)

const ScopeName = "social"

type Store struct {
	Cluster   *gocb.Cluster
	Scope     *gocb.Scope
	contents  *gocb.Collection
	comments  *gocb.Collection
	reactions *gocb.Collection
}

func Open(ctx context.Context, url, user, pass, bucket string) (*Store, error) {
	cluster, err := gocb.Connect(url, gocb.ClusterOptions{
		Authenticator:  gocb.PasswordAuthenticator{Username: user, Password: pass},
		TimeoutsConfig: gocb.TimeoutsConfig{KVTimeout: 2 * time.Second, QueryTimeout: 10 * time.Second},
		TransactionsConfig: gocb.TransactionsConfig{
			// Tek düğümlü yerel kurulumda kopya yoktur; üretimde DurabilityLevelMajority kullanılır.
			DurabilityLevel: gocb.DurabilityLevelNone,
		},
	})
	if err != nil {
		return nil, err
	}
	b := cluster.Bucket(bucket)
	if err := b.WaitUntilReady(30*time.Second, &gocb.WaitUntilReadyOptions{Context: ctx}); err != nil {
		return nil, fmt.Errorf("bucket hazır değil: %w", err)
	}
	s := b.Scope(ScopeName)
	st := &Store{cluster, s, s.Collection("contents"), s.Collection("comments"), s.Collection("reactions")}
	return st, st.migrate(ctx, b)
}

var indexes = []string{
	// Etiket araması: dizideki her etiket için ayrı indeks kaydı, yeniden eskiye.
	`CREATE INDEX contents_by_tag IF NOT EXISTS
	   ON contents (DISTINCT ARRAY t FOR t IN tags END, META().id DESC) WHERE status = "published"`,
	// Gündem sorgusunun bütün alanları indekste: belgeye gidilmez (covering index).
	`CREATE INDEX contents_trend IF NOT EXISTS
	   ON contents (META().id, tags, reactions) WHERE status = "published"`,
	`CREATE INDEX comments_by_content IF NOT EXISTS ON comments (content_id, META().id)`,
}

func (s *Store) migrate(ctx context.Context, b *gocb.Bucket) error {
	m := b.CollectionsV2()
	if err := m.CreateScope(ScopeName, nil); err != nil && !errors.Is(err, gocb.ErrScopeExists) {
		return err
	}
	for _, name := range []string{"contents", "comments", "reactions"} {
		if err := m.CreateCollection(ScopeName, name, nil, nil); err != nil && !errors.Is(err, gocb.ErrCollectionExists) {
			return err
		}
	}
	for _, q := range indexes {
		// Yeni koleksiyonu sorgu servisi bir süre sonra görür.
		if err := retry(ctx, 60, func() error { return s.run(ctx, q, nil, nil) }); err != nil {
			return fmt.Errorf("indeks kurulamadı: %w", err)
		}
	}
	return nil
}

func retry(ctx context.Context, times int, do func() error) (err error) {
	for range times {
		if err = do(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return err
}

func (s *Store) run(ctx context.Context, q string, params map[string]any, each func(*gocb.QueryResult) error) error {
	return s.query(ctx, q, params, gocb.QueryScanConsistencyNotBounded, each)
}

func (s *Store) query(ctx context.Context, q string, params map[string]any, c gocb.QueryScanConsistency, each func(*gocb.QueryResult) error) error {
	rows, err := s.Scope.Query(q, &gocb.QueryOptions{
		NamedParameters: params, ScanConsistency: c, Context: ctx, Adhoc: each == nil,
	})
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if each != nil {
			if err := each(rows); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}

func collect[T any](into *[]T) func(*gocb.QueryResult) error {
	return func(r *gocb.QueryResult) error {
		var v T
		err := r.Row(&v)
		*into = append(*into, v)
		return err
	}
}

func translate(err error) error {
	switch {
	case errors.Is(err, gocb.ErrDocumentNotFound):
		return content.ErrNotFound
	}
	return err
}

// Create yeni belge yazar. Taslaklar süreli yazılır; unutulan taslağı Couchbase siler.
func (s *Store) Create(ctx context.Context, c content.Content) (gocb.Cas, error) {
	opts := &gocb.InsertOptions{Context: ctx}
	if c.Status == content.StatusDraft {
		opts.Expiry = content.DraftTTL
	}
	res, err := s.contents.Insert(c.ID, c, opts)
	if err != nil {
		return 0, translate(err)
	}
	return res.Cas(), nil
}

func (s *Store) Get(ctx context.Context, id string) (c content.Content, cas gocb.Cas, err error) {
	res, err := s.contents.Get(id, &gocb.GetOptions{Context: ctx})
	if err != nil {
		return c, 0, translate(err)
	}
	return c, res.Cas(), res.Content(&c)
}

// Edit içeriği yalnızca okunan sürüm hâlâ güncelse değiştirir. Arada gelen bir tepki
// CAS'ı bozar ama sürümü değiştirmez; bu durumda belge yeniden okunup denenir.
func (s *Store) Edit(ctx context.Context, id string, revision int, change func(*content.Content) error) (c content.Content, err error) {
	for range 10 {
		var cas gocb.Cas
		if c, cas, err = s.Get(ctx, id); err != nil {
			return c, err
		}
		if c.Revision != revision {
			return c, content.ErrStale
		}
		if err = change(&c); err != nil {
			return c, err
		}
		c.Revision, c.UpdatedAt = revision+1, time.Now().UTC()
		// Alt belge işlemi: yalnızca değişen alanlar yazılır, sayaçlara dokunulmaz.
		_, err = s.contents.MutateIn(id, []gocb.MutateInSpec{
			gocb.ReplaceSpec("text", c.Text, nil),
			gocb.ReplaceSpec("tags", c.Tags, nil),
			gocb.ReplaceSpec("revision", c.Revision, nil),
			gocb.ReplaceSpec("updated_at", c.UpdatedAt, nil),
		}, &gocb.MutateInOptions{Cas: cas, PreserveExpiry: true, Context: ctx})
		if !errors.Is(err, gocb.ErrCasMismatch) && !errors.Is(err, gocb.ErrDocumentExists) {
			return c, translate(err)
		}
	}
	return c, content.ErrStale
}

// Publish taslağı yayına alır. Expiry verilmediği için belgenin süresi de kalkar.
func (s *Store) Publish(ctx context.Context, id string) (gocb.Cas, error) {
	res, err := s.contents.MutateIn(id, []gocb.MutateInSpec{
		gocb.ReplaceSpec("status", content.StatusPublished, nil),
		gocb.ReplaceSpec("updated_at", time.Now().UTC(), nil),
	}, &gocb.MutateInOptions{Context: ctx})
	if err != nil {
		return 0, translate(err)
	}
	return res.Cas(), nil
}

// React bir kullanıcının tepkisini bir kez sayar. Tepki belgesi ve içerikteki sayaç
// aynı işlemde (transaction) değişir: ya ikisi de yazılır ya hiçbiri.
func (s *Store) React(ctx context.Context, id, user, kind string) (err error) {
	// Aynı kullanıcının iki isteği aynı anda ilk tepkiyi yazarsa biri "belge var" hatası alır;
	// yeniden denenince mevcut tepkiyi görür.
	for range 5 {
		if err = s.react(id, user, kind); !errors.Is(err, gocb.ErrDocumentExists) {
			break
		}
	}
	return translate(err)
}

func (s *Store) react(id, user, kind string) error {
	key := id + "::" + user
	_, err := s.Cluster.Transactions().Run(func(tx *gocb.TransactionAttemptContext) error {
		doc, err := tx.Get(s.contents, id)
		if err != nil {
			return err
		}
		var c content.Content
		if err := doc.Content(&c); err != nil {
			return err
		}
		if c.Status != content.StatusPublished {
			return gocb.ErrDocumentNotFound
		}
		old, err := tx.Get(s.reactions, key)
		switch {
		case errors.Is(err, gocb.ErrDocumentNotFound):
			if _, err := tx.Insert(s.reactions, key, map[string]string{"kind": kind}); err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			var prev struct {
				Kind string `json:"kind"`
			}
			if err := old.Content(&prev); err != nil {
				return err
			}
			if prev.Kind == kind {
				return nil
			}
			c.Reactions[prev.Kind]--
			if _, err := tx.Replace(old, map[string]string{"kind": kind}); err != nil {
				return err
			}
		}
		if c.Reactions == nil {
			c.Reactions = map[string]int{}
		}
		c.Reactions[kind]++
		_, err = tx.Replace(doc, c)
		return err
	}, nil)
	return err
}

func (s *Store) AddComment(ctx context.Context, c content.Comment) error {
	found, err := s.contents.Exists(c.ContentID, &gocb.ExistsOptions{Context: ctx})
	if err != nil {
		return err
	}
	if !found.Exists() {
		return content.ErrNotFound
	}
	_, err = s.comments.Insert(c.ID, c, &gocb.InsertOptions{Context: ctx})
	return err
}

// Comments RequestPlus kullanır: kullanıcı az önce yazdığı yorumu hemen görmelidir.
func (s *Store) Comments(ctx context.Context, id, after string, limit int) ([]content.Comment, error) {
	out := []content.Comment{}
	err := s.query(ctx, `
		SELECT RAW c FROM comments c
		WHERE c.content_id = $id AND META(c).id > $after
		ORDER BY META(c).id LIMIT $limit`,
		map[string]any{"id": id, "after": after, "limit": limit},
		gocb.QueryScanConsistencyRequestPlus, collect(&out))
	return out, err
}

const ByTagQuery = `
	SELECT RAW c FROM contents c
	WHERE c.status = "published"
	  AND ANY t IN c.tags SATISFIES t = $tag END
	  AND META(c).id < $before
	ORDER BY META(c).id DESC LIMIT $limit`

// ByTag indeksin birkaç milisaniye geriden gelmesini kabul eder, karşılığında beklemez.
func (s *Store) ByTag(ctx context.Context, tag, before string, limit int) ([]content.Content, error) {
	out := []content.Content{}
	err := s.run(ctx, ByTagQuery, map[string]any{"tag": tag, "before": before, "limit": limit}, collect(&out))
	return out, err
}

// Trends son saatlerdeki etiketleri içerik ve tepki sayısıyla özetler.
func (s *Store) Trends(ctx context.Context, since time.Time, limit int) ([]content.Trend, error) {
	out := []content.Trend{}
	err := s.run(ctx, `
		SELECT tag, COUNT(*) AS contents,
		       SUM(ARRAY_SUM(OBJECT_VALUES(c.reactions))) AS reactions
		FROM contents c UNNEST c.tags AS tag
		WHERE c.status = "published" AND META(c).id >= $since
		GROUP BY tag
		ORDER BY contents + reactions DESC, tag
		LIMIT $limit`,
		map[string]any{"since": fmt.Sprintf("%012x", since.UnixMilli()), "limit": limit}, collect(&out))
	return out, err
}
