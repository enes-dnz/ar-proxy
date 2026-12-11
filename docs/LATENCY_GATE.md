# Gecikme kapısı: "eklenen gecikme ≤ 80 ms" (PLAN.md P1/P2 kapısı)

`ar-probe` RALPH gibi davranan bir WebRTC izleyicidir (`internal/viewer`): `/ws/ext` sinyalleşmesi, recvonly video,
her tam AU'nun varış anı ve SEI `ts_mono_ns`'i. Derleme: `go build -tags pion -o ar-probe ./cmd/ar-probe`.

## 1) Eşli ölçüm (önerilen): saat ofseti gerekmez
```
ar-probe pair -direct ws://DRONE_IP/ws/ext -proxy ws://PROXY_IP:PORT/ws/ext -dur 60s \
              -H x-fm-session=... -H mvc-caller=... -H "Authorization=..." -out pair.json
```
Aynı makinede iki izleyici aynı anda bağlanır. Aynı kare iki yolda da aynı SEI damgasını taşır; kare başına
(proxy'li varış − doğrudan varış) = proxy'nin (+worker'ın) eklediği gecikme. Çıktı `verdict`: PASS / FAIL / BORDERLINE / NO_DATA
(P95 ≤ bütçe; ±2 ms ölçüm payı dahil). `only_direct` = proxy yolunda hiç gelmeyen kare (IDR beklerken düşenler).
Çıkış kodu FAIL ise 1.
Dikkat: drone aynı anda iki izleyiciye yayın yapar (Wi-Fi yükü artar, drone tek izleyiciyle sınırlıysa eşli mod çalışmaz).
Başlıkları RALPH'ınkilerle aynı ver (proxy loglarında/`events.jsonl`'de görünen `x-fm-session`, `mvc-caller` ...).

## 2) Ayrık koşu: iki ayrı ölçüm + karşılaştırma
```
ar-probe run -url ws://DRONE_IP/ws/ext      -drone DRONE_IP:PORT -dur 60s -out direct.json
ar-probe run -url ws://PROXY_IP:PORT/ws/ext -drone DRONE_IP:PORT -dur 60s -out proxied.json
ar-probe compare -budget 80 direct.json proxied.json
```
Her koşu "yakalanma → izleyiciye varış"ı `clocksync` ofsetiyle ölçer (drone'un `GetSyncData` sondası, ±RTT/2); fark = eklenen gecikme.

## 3) Proxy içi sürekli ölçüm (`/status`)
`clock` (ofset, en iyi RTT, belirsizlik, drift ppm), `relay.capture_to_proxy_in_ms` (yakalanma → proxy'ye AU girişi),
`relay.capture_to_proxy_out_ms` (→ proxy'den işlenmiş AU çıkışı; worker açıkken), `worker.worker_total_ms`.
`events.jsonl`: her 10 sn'de `clock`, kare başına `pose` (`cap_to_out_ms` dahil). Kapatmak için `AR_CLOCKSYNC_S=0`.
Drone gRPC kimlik başlığı istiyorsa: `AR_PROBE_HEADERS="x-fm-session=..,mvc-caller=.."`.

## Ne ölçmez
Kapı "izleyiciye tam AU varışı"na kadardır. RALPH'ta decode + ekrana çizim her iki yolda da aynı olduğu için eklenen gecikmeyi
etkilemez, ama mutlak "cam-cama" gecikme için RALPH içinde SEI `ts_mono_ns` ile ekran zamanını ayrıca ölçmek gerekir.
