# binance-rsi-mfi

Quét toàn bộ cặp spot `*/USDT` trên Binance và lọc ra những cặp đang **quá bán / quá mua** theo hai chỉ báo **RSI** và **MFI**, trên nhiều khung thời gian cùng lúc.

Viết bằng Go thuần (chỉ một dependency: driver MySQL), không cần API key — chỉ dùng endpoint market data công khai.

---

## Cache MySQL

Nến đã đóng thì không bao giờ đổi, nên chúng được lưu vào MySQL và **lần quét sau bỏ hẳn request** nếu chu kỳ nến chưa sang cây mới. Đây là chỗ nhanh lên thật sự: scan bị giới hạn bởi tốc độ request (25 req/s), không phải băng thông, nên chỉ tiết kiệm dung lượng response thì vô nghĩa.

Đo thực tế, 469 cặp × 2 khung `4h,1d`:

| | Thời gian |
|---|---|
| Lần 1 — cache rỗng | **38.1s** |
| Lần 2 — cache ấm | **5.3s** |

Quy tắc: nếu DB đã có cây nến **đang hình thành** của khung đó thì mọi nến đã đóng đều có sẵn → không gọi Binance. Cây `1d` chỉ cần tải lại mỗi ngày một lần, `4h` mỗi 4 tiếng, còn `15m` thì 15 phút. Nếu thiếu, chỉ tải phần đuôi từ cây nến mới nhất đang giữ (`startTime`) thay vì tải lại toàn bộ 200 nến.

Web còn lưu từng lần quét vào bảng `scan_runs`; mở trang là thấy kết quả cũ **ngay** (`GET /api/last`, ~5ms) kèm badge "kết quả đã lưu lúc…", thay vì ngồi chờ 75 giây.

Bật cache:

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi up -d mysql web
```

Compose đã cấu hình sẵn biến `MYSQL_DSN`. Chạy trực tiếp thì truyền `-mysql` hoặc đặt biến môi trường `MYSQL_DSN`:

```bash
go run ./cmd/scanner -mysql "scanner:scanner@tcp(127.0.0.1:3306)/scanner?parseTime=true&charset=utf8mb4&loc=UTC"
```

Bỏ trống thì mọi thứ chạy y như cũ, không cần MySQL. Nếu MySQL chết giữa chừng, scan vẫn chạy tiếp bằng cách gọi thẳng Binance và in một dòng cảnh báo.

Dung lượng: 469 cặp × 2 khung × 200 nến ≈ 172k dòng ≈ 32 MB. Bảng `klines` khoá chính `(symbol, interval_name, open_time)` nên không phình theo số lần quét; `scan_runs` giữ 200 lần gần nhất (`-keep-runs`).

> Tài khoản MySQL trong `docker-compose.yml` là `scanner/scanner` dùng cho môi trường local, và cổng 3306 **không** publish ra host. Đổi mật khẩu trước khi đưa lên đâu đó công khai.

---

## Giao diện web

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi up -d --build web
```

Mở http://localhost:8088 — chọn khung thời gian, hướng LONG/SHORT, số khung xác nhận, ngưỡng RSI/MFI ngay trên trang; có bật tự động quét lại theo chu kỳ. Đổi cổng bằng `WEB_PORT=9000 docker compose up -d web`.

Mặc định trang quét **toàn bộ** cặp USDT nên mất khoảng 75 giây; thanh tiến trình hiển thị số cặp đã xử lý (lấy từ `GET /api/progress`). Kết quả được cache 2 phút cho cùng bộ tham số.

Dashboard gọi `GET /api/scan`, trả về đúng payload JSON mà `scanner -format json` sinh ra, nên có thể dùng làm API luôn:

```bash
curl "http://localhost:8088/api/scan?intervals=1h,4h&side=long&min_confirm=2"
```

Dừng: `docker compose --project-directory D:/MP/binance-rsi-mfi down`

---

## Cách 1 — Docker (không cần cài Go)

Build image (multi-stage, kết quả ~14 MB, chạy bằng user non-root):

```bash
docker build -t binance-rsi-mfi D:/MP/binance-rsi-mfi
```

Chạy — mọi flag truyền thẳng sau tên image:

```bash
docker run --rm binance-rsi-mfi -min-confirm 2
```

Dùng `docker compose` (đã cấu hình sẵn `TZ` và mount thư mục `./out`):

```bash
docker compose run --rm scanner -side long -top 100
```

Xuất file ra host — ghi vào `/out`, file hiện ở `./out` trên máy:

```bash
docker compose run --rm scanner -format csv -out /out/signals.csv
```

Chạy nền, quét lại mỗi 15 phút (`docker compose logs -f watcher` để xem, `docker compose down` để dừng):

```bash
docker compose up -d watcher
```

Chạy test không cần rebuild image:

```bash
docker compose run --rm test
```

Hoặc chạy test ngay trong lúc build image:

```bash
docker build --target test D:/MP/binance-rsi-mfi
```

## Cách 2 — Go trực tiếp

Yêu cầu Go 1.21 trở lên.

```bash
cd D:/MP/binance-rsi-mfi && go run ./cmd/scanner
```

```bash
cd D:/MP/binance-rsi-mfi && go build -o bin/scanner.exe ./cmd/scanner
```

```bash
cd D:/MP/binance-rsi-mfi && go test ./...
```

---

## Ví dụ sử dụng

Quét **toàn bộ** cặp `*/USDT` spot (~470 cặp), 4 khung `15m/1h/4h/1d`:

```bash
go run ./cmd/scanner
```

Muốn nhanh hơn thì lọc theo thanh khoản — `-min-volume 10000000` còn khoảng 35 cặp, `-min-volume 1000000` còn khoảng 150:

```bash
go run ./cmd/scanner -min-volume 1000000
```

Chỉ lấy cặp có **ít nhất 2 khung** cùng báo tín hiệu (độ tin cậy cao hơn nhiều):

```bash
go run ./cmd/scanner -min-confirm 2
```

Chỉ tìm cơ hội **LONG** (quá bán) trong top 100 cặp thanh khoản cao nhất:

```bash
go run ./cmd/scanner -side long -top 100
```

Kiểm tra vài cặp cụ thể (bỏ qua mọi bộ lọc thị trường):

```bash
go run ./cmd/scanner -symbols BTCUSDT,ETHUSDT,SOLUSDT,SUIUSDT -min-confirm 0
```

Xuất CSV để mở bằng Excel:

```bash
go run ./cmd/scanner -format csv -out signals.csv
```

Chạy liên tục, quét lại mỗi 15 phút (Ctrl+C để dừng):

```bash
go run ./cmd/scanner -watch 15m -min-confirm 2
```

Nếu `api.binance.com` bị chặn ở khu vực của bạn, đổi sang host market-data công khai:

```bash
go run ./cmd/scanner -base-url https://data-api.binance.vision
```

---

## Kết quả mẫu

```
Binance 2026-08-04 09:12:33 scan  |  RSI(14,wilder) 30/70  MFI(14) 20/80  |  intervals: 15m, 1h, 4h, 1d
312 pair(s) scanned in 21.4s, 7 matched

#  PAIR       SECTOR    MCAP   TIER   LISTED      AGE          PRICE      24H%    VOL24H   BIAS   HITS  15m RSI/MFI   1h RSI/MFI    4h RSI/MFI    1d RSI/MFI
-  -          -         -      -      -           -            -          -       -        -      -     -             -             -             -
1  ARBUSDT    platform  1.42B  mid    2023-03-23  established  0.4213     -9.44   88.4M    LONG   3/4   24.8/12.1 L!  27.3/18.9 L!  29.9/22.4 L   41.2/38.0
2  SUIUSDT    platform  9.80B  mid    2023-05-03  established  2.8140     -6.10   210.1M   LONG   2/4   28.1/19.3 L!  31.5/17.8 L   44.0/40.2     52.7/49.1
3  PEPEUSDT   meme      3.84B  mid    2023-05-05  established  0.00000912 +12.30  145.7M   SHORT  2/4   78.9/86.1 S!  72.4/74.0 S   61.0/58.3     55.5/51.2

Legend: value is RSI/MFI on that interval.
  L  = oversold (long bias)      L! = RSI and MFI both oversold
  S  = overbought (short bias)   S! = RSI and MFI both overbought
  n/a = pair too newly listed for that interval
  err = candles could not be fetched
```

Kết quả được sắp xếp theo: số khung xác nhận → nhóm coin → điểm mạnh tín hiệu → volume 24h.

---

## Ngày niêm yết — coin mới vs coin cũ

Binance không có field ngày niêm yết, nhưng **cây nến đầu tiên của mỗi cặp chính là ngày đó** — và nó không bao giờ đổi, nên cache vĩnh viễn. BTCUSDT ra `2017-08-17` (ngày Binance mở cửa), NVDABUSDT ra `2026-06-11`.

Phân bổ hiện tại trên 463 cặp: veteran 216, established 127, new 62, recent 58.

| Class | Tuổi |
|---|---|
| `new` | dưới 90 ngày |
| `recent` | 90 ngày – 1 năm |
| `established` | 1 – 3 năm |
| `veteran` | trên 3 năm |
| `unknown` | chưa lấy được ngày |

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi run --rm scanner -age new,recent -sort listed
```

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi run --rm scanner -age established,veteran -intervals 1h,4h
```

Cần chính xác hơn thì `-listed-after 2025-01-01` / `-listed-before` (YYYY-MM-DD). Thêm `-sort listed` để cặp niêm yết mới nhất lên đầu. Web có dropdown **Tuổi niêm yết** với hai lựa chọn gộp sẵn "Coin mới (dưới 1 năm)" và "Coin cũ (trên 1 năm)", cùng cột `Niêm yết`.

**Chi phí:** một request cho mỗi cặp (nến `1d` đầu tiên, `limit=1`), tức 463 request cho lần đầu — chạy song song nên chỉ thêm ~20 giây. Sau đó đọc từ MySQL: lần quét sau chỉ mất **557ms**. Cặp mới lên sàn được resolve dần, không phải quét lại từ đầu.

Vì tốn request nên ngày niêm yết **chỉ được lấy khi có MySQL để cache**, hoặc khi bạn thực sự dùng `-age`/`-listed-after`/`-listed-before`/`-sort listed`. Chạy CLI không có MySQL và không lọc thì cột hiện `–`.

---

## Vốn hoá

Binance không có dữ liệu supply nên vốn hoá lấy từ **CoinGecko** (free tier, không cần key), khớp theo ticker và ưu tiên coin có hạng cao nhất khi trùng ticker. Lấy top 2000 coin (`-mcap-pages 8`) phủ được **411/463** cặp; 52 cặp còn lại nằm ngoài top 2000 và mang tier `unknown`.

Phân bổ hiện tại: micro 295, small 81, unknown 52, mid 28, large 7.

| Tier | Ngưỡng |
|---|---|
| `large` | ≥ 10B |
| `mid` | 1B – 10B |
| `small` | 100M – 1B |
| `micro` | < 100M |
| `unknown` | không có dữ liệu |

Lọc bằng `-tier`, hoặc chính xác hơn bằng `-min-mcap` / `-max-mcap`:

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi run --rm scanner -tier large,mid -intervals 1h,4h
```

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi run --rm scanner -min-mcap 1e9 -sort mcap
```

Cặp không có dữ liệu vốn hoá **không bị loại** khi chưa đặt bộ lọc nào — cột vẫn hiện `–` để bạn biết là thiếu dữ liệu chứ không phải vốn hoá bằng 0. Nhưng `-max-mcap` thì loại chúng, vì không có số thì không thể chứng minh nằm dưới trần.

**Rate limit:** free tier CoinGecko chịu được khoảng 3 request/phút, nên 8 trang mất ~2 phút. Kết quả cache vào MySQL, mặc định 12 tiếng mới lấy lại (`-mcap-ttl`). Có [demo key miễn phí](https://www.coingecko.com/en/api) thì truyền `-coingecko-key` hoặc `COINGECKO_API_KEY` để rút xuống ~20 giây.

Web **không bao giờ bị chặn** vì việc này: vốn hoá được nạp từ MySQL lúc khởi động và refresh trong goroutine nền, scan chạy ngay với dữ liệu đang có. CLI thì refresh đồng bộ khi cache hết hạn — nếu chạy CLI **không có MySQL** thì vốn hoá bị bỏ qua (cột hiện `–`) trừ khi bạn thực sự dùng `-tier`/`-min-mcap`/`-max-mcap`/`-sort mcap`, để không phải chờ 2 phút chỉ để hiển thị thêm một cột.

Lưu ý về cổ phiếu token hoá: CoinGecko có niêm yết chính các token bStocks, nên `TSLAB` ra "Tesla (bStocks Tokenized Stock)" ≈ 12.6M — đó là vốn hoá của **token on-chain**, không phải vốn hoá cổ phiếu Tesla.

---

## Phân nhóm & ưu tiên coin nền tảng

Mỗi base asset được gán một nhóm; `platform` (L1/L2 — coin nền tảng) đứng đầu thứ tự ưu tiên:

`platform` → `defi` → `infra` → `ai` → `gaming` → `meme` → `stock` → `other` → `stablecoin`

Trong 463 cặp USDT hiện tại: **platform 111**, defi 64, infra 57, stock 55, gaming 51, meme 38, ai 23, chưa phân loại 64.

Hai chế độ ưu tiên qua `-sort`:

| | Thứ tự |
|---|---|
| `-sort signal` *(mặc định)* | số khung xác nhận → **nhóm** → độ mạnh → volume |
| `-sort category` | **nhóm** → số khung xác nhận → độ mạnh → volume |

Nghĩa là mặc định vẫn ưu tiên tín hiệu mạnh, nhưng khi hai cặp cùng số khung xác nhận thì coin nền tảng lên trước. Muốn coin nền tảng luôn nằm trên đầu bất kể tín hiệu thì dùng `-sort category`.

Lọc hẳn theo nhóm bằng `-category` (nhận nhiều giá trị, phân tách bằng dấu phẩy) — cũng làm scan nhanh hơn hẳn vì bớt cặp:

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi run --rm scanner -category platform -intervals 1h,4h
```

```bash
docker compose --project-directory D:/MP/binance-rsi-mfi run --rm scanner -category platform,defi -sort category
```

Trên web có sẵn hai dropdown **Nhóm coin** và **Ưu tiên**, cùng cột `Nhóm` với badge cho từng dòng.

Bảng phân loại nằm trong [internal/category/category.go](internal/category/category.go), viết tay và cố tình không đoán bừa: coin lạ rơi vào `other` thay vì bị gán sai. Thêm coin mới chỉ cần bổ sung vào slice tương ứng — có test chặn việc một asset bị liệt kê ở hai nhóm.

---

## Cách chấm điểm

Với mỗi cặp và mỗi khung thời gian:

| Điều kiện | Kết quả | Strength |
|---|---|---|
| RSI ≤ 30 **và** MFI ≤ 20 | LONG (quá bán) | 2 |
| RSI ≥ 70 **và** MFI ≥ 80 | SHORT (quá mua) | 2 |
| Chỉ một trong hai vượt ngưỡng | LONG / SHORT | 1 |
| Một chỉ báo quá bán, chỉ báo kia quá mua | NEUTRAL (mâu thuẫn) | 0 |
| Không vượt ngưỡng nào | NEUTRAL | 0 |

- **`Confirmations` (HITS)** = số khung thời gian cùng chỉ về một hướng.
- **`Bias`** = hướng chiếm đa số. Nếu số khung LONG và SHORT bằng nhau → NEUTRAL, cặp đó bị loại.
- `-min-confirm N` yêu cầu tối thiểu N khung xác nhận.

---

## Chi tiết chỉ báo

**RSI** mặc định dùng làm mượt **Wilder (RMA)** — đúng chuẩn gốc và khớp với TradingView. Dùng `-smoothing sma` nếu muốn trung bình trượt đơn giản (nhanh nhạy hơn, hay gặp trong các script pandas).

**MFI** = RSI có trọng số khối lượng, tính trên typical price `(high+low+close)/3`. Nến có typical price không đổi không được tính vào cả dòng tiền dương lẫn âm.

Mặc định `-closed-only=true`: **bỏ qua cây nến đang chạy**, chỉ tính trên nến đã đóng, nên kết quả không nhấp nháy trong phiên. Đặt `-closed-only=false` nếu muốn tín hiệu realtime.

`-klines 200` là số nến tải về mỗi khung. Wilder cần warm-up dài, đừng để dưới ~100 nếu muốn số liệu khớp TradingView.

---

## Toàn bộ flag

| Flag | Mặc định | Ý nghĩa |
|---|---|---|
| `-quote` | `USDT` | Quote asset cần quét |
| `-symbols` | | Danh sách cặp cụ thể, bỏ qua bộ lọc thị trường |
| `-category` | | Lọc theo nhóm: `platform`, `defi`, `infra`, `ai`, `gaming`, `meme`, `stock`, `other` |
| `-sort` | `signal` | `signal` (tín hiệu trước), `category` (coin nền tảng trước), `mcap` (vốn hoá lớn trước) hoặc `listed` (niêm yết mới nhất trước) |
| `-age` | | Lọc tuổi niêm yết: `new`, `recent`, `established`, `veteran`, `unknown` |
| `-listed-after` / `-listed-before` | | Niêm yết từ / trước ngày (YYYY-MM-DD) |
| `-tier` | | Lọc vốn hoá: `large`, `mid`, `small`, `micro`, `unknown` |
| `-min-mcap` / `-max-mcap` | `0` | Vốn hoá tối thiểu / tối đa (USD), ví dụ `1e9` |
| `-mcap-pages` | `8` | Số trang CoinGecko (250 coin/trang) khi refresh |
| `-mcap-ttl` | `12h` | Vốn hoá cache bao lâu (0 = không bao giờ lấy lại) |
| `-coingecko-key` | `$COINGECKO_API_KEY` | Demo key CoinGecko, nới rate limit |
| `-intervals` | `15m,1h,4h,1d` | Các khung thời gian |
| `-klines` | `200` | Số nến tải mỗi khung (tối đa 1000) |
| `-closed-only` | `true` | Bỏ nến đang hình thành |
| `-rsi-period` / `-mfi-period` | `14` | Chu kỳ chỉ báo |
| `-smoothing` | `wilder` | `wilder` hoặc `sma` |
| `-rsi-low` / `-rsi-high` | `30` / `70` | Ngưỡng RSI |
| `-mfi-low` / `-mfi-high` | `20` / `80` | Ngưỡng MFI |
| `-min-volume` | `0` | Volume 24h tối thiểu (0 = quét tất cả ~470 cặp) |
| `-top` | `0` | Chỉ giữ N cặp thanh khoản cao nhất (0 = không giới hạn) |
| `-include-stable` | `false` | Cho phép cặp stablecoin (USDCUSDT…) |
| `-include-leveraged` | `false` | Cho phép token đòn bẩy (BTCUPUSDT…) |
| `-min-confirm` | `1` | Số khung tối thiểu phải xác nhận |
| `-side` | `both` | `long`, `short` hoặc `both` |
| `-workers` | `8` | Số goroutine quét song song |
| `-rps` | `25` | Giới hạn request/giây tới Binance |
| `-timeout` | `5m` | Timeout cho một lượt quét |
| `-format` | `table` | `table`, `json`, `csv` |
| `-out` | | Ghi ra file thay vì stdout |
| `-watch` | `0` | Quét lặp lại theo chu kỳ, ví dụ `15m` |
| `-quiet` | `false` | Ẩn tiến trình |
| `-mysql` | `$MYSQL_DSN` | DSN MySQL để cache nến (rỗng = tắt cache) |

---

## Cấu trúc project

```
cmd/scanner/main.go        CLI: flag, vòng lặp watch, ghi output
cmd/web/main.go            HTTP server + /api/scan, /api/last, /api/progress
cmd/web/static/            dashboard: HTML/CSS/JS thuần, nhúng bằng go:embed
internal/binance/          client REST read-only + rate limiter + retry
internal/indicator/        RSI (Wilder/SMA) và MFI, trả về full series
internal/category/         phân nhóm base asset, thứ tự ưu tiên
internal/marketcap/        client CoinGecko, phân tier vốn hoá
internal/listing/          phân loại tuổi niêm yết
internal/scanner/          chọn thị trường, quét song song, chấm điểm tín hiệu
internal/store/            cache nến + lịch sử quét trên MySQL
internal/report/           render table / JSON / CSV
Dockerfile                 3 stage: build -> test -> runtime alpine
docker-compose.yml         service mysql / web / scanner / watcher / test
```

CLI và web dùng chung engine trong `internal/`; `/api/scan` render bằng chính `report.Render(..., report.JSON, ...)` nên hai bên không bao giờ lệch nhau.

Mỗi package đều có test; `internal/scanner` test chạy trên một fake Binance server (`httptest`) và một cache in-memory, nên `go test ./...` không cần mạng lẫn MySQL.

---

## Lưu ý

Rate limit: quét toàn bộ ~470 cặp × 4 khung ≈ 1880 request. Với `-rps 25` mất khoảng 75 giây, tiêu tốn ~3000 weight/phút — an toàn dưới hạn mức 6000/phút của Binance. Tăng `-rps` sẽ nhanh hơn nhưng dễ dính HTTP 429 (client tự động retry với backoff, còn 418 nghĩa là IP đã bị ban tạm thời).

Giảm bớt số request bằng cách bớt khung thời gian (`-intervals 1h,4h`) hoặc lọc thanh khoản (`-min-volume`), vì tổng request = số cặp × số khung.

Đây là công cụ hiển thị chỉ báo kỹ thuật, **không phải lời khuyên đầu tư**. RSI/MFI quá bán không có nghĩa giá sẽ tăng — trong xu hướng giảm mạnh chỉ báo có thể nằm vùng quá bán rất lâu.
