# İçerik Deposu

İçerik, taslak, yorum, tepki ve gündem servisi. **Go, Couchbase, SQL++.**

Bu proje belge veritabanının asıl sorularını ele alır: *Ne belgenin içinde durur, ne ayrı tutulur? İki kişi aynı belgeyi aynı anda değiştirirse ne olur?*

![Couchbase sorgu ekranı: gündem sorgusu](docs/sorgu-ekrani.png)

## Çalıştırma

```bash
docker compose up --build
```

API `http://localhost:8081`, Swagger `http://localhost:8081/docs`, Couchbase yönetim ekranı `http://localhost:8091` (yalnızca yerel: `yerel` / `yerel-parola`).

```bash
docker compose run --rm test     # gerçek Couchbase üzerinde testler
docker compose run --rm newman   # Postman koleksiyonu
docker compose run --rm bench    # 100.000 belgeyle ölçüm (mevcut içerikleri siler)
```

## Belge modeli

```json
{
  "id": "01a2528b4a7ae7a507777b083a60",
  "author": "ada",
  "text": "İlk uçuş başarılı",
  "tags": ["havacılık", "robotik"],
  "media": [{ "kind": "image", "url": "https://ornek.test/ucus.png", "alt": "Uçuş anı" }],
  "status": "published",
  "revision": 2,
  "reactions": { "like": 12, "celebrate": 3 }
}
```

| Koleksiyon | Neden ayrı? |
|---|---|
| `contents` | Etiket, medya ve sayaçlar içerikle birlikte okunur ve sınırlıdır; gömülüdür |
| `comments` | Sınırsız büyür ve sayfa sayfa okunur |
| `reactions` | Kullanıcı başına bir belge; "bir kişi bir kez" kuralını anahtar sağlar |

## Kararlar

- **Düzenleme CAS'a değil sürüm numarasına bağlı.** CAS her beğenide değişir. İlk tasarımda popüler bir içeriği yazarı düzenleyemiyordu. Şimdi `revision` yalnızca metin ya da etiket değişince artar; CAS araya giren yazmaları yakalamak için içeride kullanılır. Eski sürümle gelen düzenleme `409` alır.
- **Tepki ve sayaç tek işlemde.** İki belge Couchbase transaction ile birlikte değişir; sayaç gerçek tepkilerden sapmaz.
- **Alt belge işlemleri.** Düzenleme yalnızca değişen alanları yazar, belgenin tamamını göndermez.
- **Taslak kendiliğinden silinir.** Yedi günlük süre (TTL) düzenlemede korunur, yayınlanınca kalkar.
- **Tutarlılık sorguya göre seçilir.** Yorumlarda `RequestPlus`: yazan kişi yorumunu hemen görür. Gündem ve etikette birkaç milisaniyelik gecikme kabul edilir.
- **Kimliği bilinen belge SQL++ ile değil KV ile okunur.**

Gündem sorgusunun gereken bütün alanları indekstedir. Planda `Fetch` adımı yoktur, belgeye hiç gidilmez:

![Sorgu planı](docs/sorgu-plani.png)

## Ölçüm

100.000 belge; tarama 5, diğerleri 30 tekrarın ortancası. Servis ve Couchbase aynı dizüstü bilgisayarda.

| Erişim | Süre |
|---|---:|
| Etiket araması, birincil indeks taraması | 618,03 ms |
| Etiket araması, `contents_by_tag` indeksi | 1,83 ms |
| Tek belge, SQL++ `USE KEYS` | 0,19 ms |
| Tek belge, KV `Get` | 0,06 ms |

Tarama satırı `created_at` ile sıralar; indeksli sorgu zamanı da taşıyan belge kimliğiyle.

## Sınırlar

- Yerel kurulum tek düğümdür ve kopya yoktur. Üretimde en az üç düğüm ve `DurabilityLevelMajority` gerekir.
- Aynı içeriğe aynı anda çok sayıda tepki gelirse transaction'lar birbirini bekler. Çok popüler içerikte sayaç parçalara bölünmelidir.
- `X-User` başlığını öndeki geçit ekler: [api-gecidi](https://github.com/kayabetul744/api-gecidi).
