# CacheStorm

## Test sırasında RAM / /tmp disiplini

Bu makinede `/tmp` RAM'de (tmpfs) durur; testler orada büyük dosya bırakırsa RAM ve swap tükenir. Testleri çalıştırırken:

- Büyük çıktı, fixture, build cache, repro/benchmark verisini `/tmp` veya scratchpad'e yazma. Gerekirse proje içinde gitignore'lu bir dizin kullan.
- Geçici dosyaları test bitince sil (`t.TempDir()`, `afterAll` cleanup, `trap ... EXIT` vb.). Elle oluşturduğun `/tmp/...` dizinlerini işin sonunda kaldır.
- Testleri sınırsız paralel koşturma: `go test -p 2 -parallel 4`, `vitest --pool=forks --poolOptions.forks.maxForks=2`, `pytest -n 2`, `cargo test -j 2` gibi sınırla. Tüm paketleri tek seferde koşturmak yerine ilgili paketi/dosyayı seç.
- Bellek yiyebilecek işleri (fuzz, benchmark, yük testi, büyük veri üretimi) `ulimit -v` veya `systemd-run --user --scope -p MemoryMax=4G` ile sınırla ve boyutu küçük tut.
- Başlamadan `free -h; df -h /tmp` ile bak. `/tmp` %50'nin üzerindeyse veya boş RAM 4 GB'ın altındaysa önce temizle.
- Arka planda başlattığın test/sunucu/watch süreçlerini işin sonunda öldür.
