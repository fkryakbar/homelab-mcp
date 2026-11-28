# HomeLab MCP

HomeLab MCP menghubungkan Hermes Agent dengan ESP32. Hermes memanggil tool lewat MCP Streamable HTTP. ESP32 membuka WebSocket ke bridge dan mengirim nama perangkat, deskripsi, dan tool yang sedang tersedia. Setiap tool muncul dengan nama seperti `kamar__set_led`.

Saat ESP32 tersambung ulang atau mengirim daftar baru, bridge memperbarui katalog selama proses Go berjalan. Katalog disimpan di memori dan berisi tool dari perangkat yang terhubung.

## Menjalankan server Go

Gunakan Go 1.25 atau yang lebih baru. Dari direktori proyek, jalankan perintah berikut.

```sh
go mod download
go test ./...
go build -o bin/homelab-mcp ./cmd/homelab-mcp
```

Konfigurasikan dua variabel di lingkungan proses Go. Untuk VPS dengan `systemd`, simpan nilainya di `/etc/homelab-mcp.env` dengan izin `0600`.

```dotenv
HOMELAB_MCP_TOKEN=ganti-dengan-token-hermes
HOMELAB_DEVICE_TOKENS={"kamar":"ganti-dengan-token-esp32-kamar"}
```

Buat setiap token secara terpisah dengan `openssl rand -hex 32`. Bearer token MCP digunakan oleh Hermes. Peta `HOMELAB_DEVICE_TOKENS` memasangkan ID setiap ESP32 dengan tokennya. Muat ulang proses Go saat mengubah kredensial melalui file lingkungan.

Server mendengarkan di `127.0.0.1:8080`. Untuk pengembangan di PowerShell, set kedua variabel dengan `$env:HOMELAB_MCP_TOKEN` dan `$env:HOMELAB_DEVICE_TOKENS`, lalu jalankan `go run ./cmd/homelab-mcp`. Endpoint `http://127.0.0.1:8080/healthz` mengembalikan `ok`.

## Docker dari GitHub Actions

Workflow **Build and publish Docker image** membangun image Linux AMD64 dan memeriksa `/healthz`. Run dari default branch memublikasikan image ke **Packages** sebagai `ghcr.io/<owner>/<repo>:latest` dengan `GITHUB_TOKEN` bawaan Actions. Gunakan huruf kecil untuk nama owner dan repo pada alamat image. [Publikasi ke GitHub Container Registry](https://docs.github.com/en/actions/tutorials/publish-packages/publish-docker-images#publishing-images-to-github-packages)

Buat `/etc/homelab-mcp.env` seperti contoh di atas. Untuk package privat, login di VPS dengan `sudo docker login ghcr.io --username AKUN_GITHUB` dan masukkan token GitHub classic dengan cakupan `read:packages`. Isi alamat image sesuai repo, lalu jalankan perintah berikut saat port host 8080 tersedia. [Autentikasi GHCR](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry#authenticating-to-the-container-registry)

```sh
image=ghcr.io/owner/homelab-mcp:latest
sudo docker pull "$image"
sudo docker run --detach --name homelab-mcp --restart unless-stopped \
  --env-file /etc/homelab-mcp.env \
  --publish 127.0.0.1:8080:8080 \
  "$image"
```

Setiap build yang lulus pemeriksaan juga menyediakan arsip `homelab-mcp.tar` pada artefak run. Setelah mengekstrak arsip, jalankan `sudo docker load --input homelab-mcp.tar` untuk memuat tag lokal `homelab-mcp:latest` dan tag SHA commit. [Mengunduh artefak workflow](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/download-workflow-artifacts)

Di dalam container, `HOMELAB_LISTEN_ADDR` disetel ke `0.0.0.0:8080`. Port host `127.0.0.1:8080` dapat dijangkau Caddy di VPS. [Publikasi port Docker](https://docs.docker.com/get-started/docker-concepts/running-containers/publishing-ports/)

## VPS dengan Caddy

Arahkan domain publik ke VPS dan buka port TCP 80 serta 443 untuk HTTPS otomatis Caddy. Ganti `bridge.example.com` dengan domain tersebut dalam konfigurasi berikut. [HTTPS otomatis di Caddy](https://caddyserver.com/docs/automatic-https)

```caddyfile
bridge.example.com {
    @bridge path /mcp /devices/*/ws
    handle @bridge {
        reverse_proxy 127.0.0.1:8080 {
            header_up Host {upstream_hostport}
        }
    }
    handle {
        respond 404
    }
}
```

Caddy meneruskan upgrade WebSocket dan aliran SSE dari MCP. Header `Host` upstream menggunakan alamat loopback agar sesuai dengan pemeriksaan host SDK MCP. Rute ini ditujukan untuk klien native dan menolak header `Origin`. [Caddy reverse proxy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy) · [Opsi transport SDK MCP](https://pkg.go.dev/github.com/modelcontextprotocol/go-sdk@v1.8.0/mcp#StreamableHTTPOptions)

Salin binary Linux ke `/usr/local/bin/homelab-mcp`. Gunakan unit berikut sebagai `/etc/systemd/system/homelab-mcp.service`.

```ini
[Unit]
Description=HomeLab MCP
After=network-online.target
Wants=network-online.target

[Service]
DynamicUser=yes
EnvironmentFile=/etc/homelab-mcp.env
ExecStart=/usr/local/bin/homelab-mcp
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now homelab-mcp
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy
journalctl -u homelab-mcp -f
```

## Firmware ESP32

1. Buka `firmware/esp32_led/esp32_led.ino` dengan Arduino IDE. Target referensi adalah **ESP32 Dev Module** dengan [Arduino-ESP32 3.3.12](https://github.com/espressif/arduino-esp32/releases/tag/3.3.12), [WebSockets 2.7.2](https://github.com/Links2004/arduinoWebSockets/releases/tag/2.7.2), dan [ArduinoJson 7.4.3](https://github.com/bblanchon/ArduinoJson/releases/tag/v7.4.3).
2. Salin `secrets.h.example` ke `secrets.h` di folder sketch. Isi Wi-Fi, domain VPS, ID, token perangkat, dan PEM root CA yang memverifikasi sertifikat domain. Gunakan hostname saja untuk `HOMELAB_HOST`. Sesuaikan pin dan polaritas untuk LED uji.
3. Unggah sketch. ESP32 menyinkronkan waktu sebelum membuka WSS, lalu mendaftarkan `get_led` dan `set_led`. Pantau Serial Monitor pada 115200 baud untuk status registrasi.

Isi PEM di dalam string multibaris C++ seperti ini dengan sertifikat root CA yang sebenarnya.

```cpp
static constexpr char HOMELAB_ROOT_CA[] = R"pem(-----BEGIN CERTIFICATE-----
...
-----END CERTIFICATE-----
)pem";
```

Dari Arduino CLI dengan core dan library terpasang, gunakan perintah ini untuk kompilasi.

```sh
arduino-cli compile --fqbn esp32:esp32:esp32 firmware/esp32_led
```

Untuk menambah tool, tambahkan handler dan entri pada tabel `tools` di sketch. `sendManifest()` mengirim nama, deskripsi, dan JSON Schema dari tabel tersebut. Firmware mendaftar setelah boot dan setiap reconnect. Firmware yang mengubah daftar saat berjalan juga dapat memanggil `sendManifest()` kembali.

## Memasang di Hermes Agent

Simpan `HOMELAB_MCP_TOKEN` di `.env` profil Hermes, yaitu `~/.hermes/.env` untuk profil default. Tambahkan entri berikut ke `~/.hermes/config.yaml`. [Konfigurasi MCP Hermes](https://hermes-agent.nousresearch.com/docs/reference/mcp-config-reference)

```yaml
mcp_servers:
  homelab:
    url: "https://bridge.example.com/mcp"
    headers:
      Authorization: "Bearer ${HOMELAB_MCP_TOKEN}"
```

Jalankan `hermes mcp test homelab`. Saat ESP32 online, coba minta Hermes menyalakan LED kamar lalu membaca statusnya. Hermes yang menerima `notifications/tools/list_changed` dapat mengambil ulang daftar tool secara otomatis. Gunakan `/reload-mcp` untuk memuat ulang konfigurasi atau menyegarkan daftar secara manual. Jika preflight versi Hermes Anda menolak respons awal GET karena sesi MCP belum terbentuk, set `skip_preflight: true` pada entri `homelab`. [Discovery dan reload Hermes](https://hermes-agent.nousresearch.com/docs/user-guide/features/mcp#dynamic-tool-discovery) · [Referensi `skip_preflight`](https://hermes-agent.nousresearch.com/docs/reference/mcp-config-reference#server-keys)

## Protokol perangkat v1

Hubungkan ke `wss://<domain>/devices/<device_id>/ws` dengan `Authorization: Bearer <device_token>`. Pesan berupa JSON teks dengan batas 12 KiB. Kirim `register` sebagai pesan pertama dalam lima detik setelah upgrade.

```json
{
  "type": "register",
  "version": 1,
  "device_id": "kamar",
  "name": "Lampu kamar",
  "description": "ESP32 pengontrol LED kamar.",
  "tools": [
    {
      "name": "set_led",
      "description": "Nyalakan atau matikan LED.",
      "input_schema": {
        "type": "object",
        "properties": {"on": {"type": "boolean"}},
        "required": ["on"],
        "additionalProperties": false
      }
    }
  ]
}
```

- `device_id` harus sama dengan ID pada URL. ID dan nama tool dibatasi 24 karakter dengan huruf kecil, angka, dan garis bawah tunggal di antara bagian nama. Gunakan JSON Schema mandiri bertipe `object`. Tool yang menerima objek kosong bisa memakai `{"type":"object","additionalProperties":false}`.
- Bridge mengonfirmasi dengan `{"type":"registered"}` atau mengembalikan `{"type":"error","code":"invalid_manifest","message":"..."}`. Registrasi ulang menggantikan seluruh daftar sekaligus. `"tools":[]` menarik seluruh tool perangkat dari katalog.
- Bridge mengirim `{"type":"invoke","request_id":"...","tool":"set_led","arguments":{"on":true}}`. Setelah menjalankan perintah, kirim `{"type":"result","request_id":"...","ok":true,"data":{"on":true}}`. Untuk kegagalan gunakan `"ok":false` dan string `error`. Bridge menyalin data hasil ke konten MCP terstruktur dan teks.
- Bridge menerima satu panggilan aktif per perangkat. Timeout lima detik menutup sesi perangkat agar ESP32 dapat tersambung dan mendaftar ulang. Jika koneksi terputus saat panggilan aktif, hasilnya dilaporkan sebagai belum diketahui. Baca status perangkat sebelum mengulangi perintah yang hasilnya belum diketahui.

## Verifikasi

Jalankan `go test -race ./...` pada host dengan toolchain C yang didukung Go. Suite integrasi membuka sesi MCP serta koneksi WebSocket perangkat simulasi dan memeriksa pembaruan katalog, pemanggilan tool, validasi, dan reconnect.

Pada ESP32 fisik, periksa bahwa `set_led` mengubah LED dan `get_led` melaporkan status yang sama. Ubah daftar tool pada sketch, unggah ulang, lalu jalankan `/reload-mcp` di Hermes dan periksa daftar baru. Putuskan dan sambungkan kembali Wi-Fi untuk memeriksa bahwa katalog mengikuti status koneksi.
