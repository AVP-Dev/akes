# Развёртывание и перенос (v0.1.0)

## Целевые платформы

Бинарник собирается без CGO (`CGO_ENABLED=0`) для `linux/amd64`, `linux/arm64` (включая Orange Pi / Raspberry Pi / VPS) и `darwin/arm64`.

## Установка на Linux

```bash
sudo useradd --system --home /opt/akes --shell /usr/sbin/nologin akes
sudo mkdir -p /opt/akes/data
sudo cp akes-linux-arm64 /opt/akes/akes
sudo cp configs/akes.example.yaml /opt/akes/akes.yaml
sudo chmod 600 /opt/akes/akes.yaml
sudo chown -R akes:akes /opt/akes

# Задать пароль администратора (без echo на TTY или через --stdin, пароль в argv запрещён)
sudo -u akes /opt/akes/akes set-password --config /opt/akes/akes.yaml

# Установить systemd unit
sudo cp deploy/akes.service /etc/systemd/system/akes.service
sudo systemctl daemon-reload
sudo systemctl enable --now akes
```

> Примечание: в `deploy/akes.service` заданы `ProtectSystem=strict`, `ProtectHome=true` и `NoNewPrivileges=true`. Убедитесь, что `bwrap` и используемые CLI-бинарники доступны в `/usr/local/bin` или `/opt/akes`, а при использовании `/setup` через веб-UI разрешите запись для `/opt/akes/akes.yaml` или задайте пароль заранее через `akes set-password`.

## Приватный доступ (WireGuard + HTTPS Reverse Proxy)

1. Оставьте `server.listen_addr: "127.0.0.1:8080"` (или IP WireGuard-интерфейса).
2. Настройте Caddy / Nginx с TLS (HTTPS обязателен для микрофона и Service Worker PWA на мобильных браузерах).
3. Включите `server.trust_proxy: true` в `akes.yaml` при работе за reverse proxy.

## Резервное копирование и восстановление

```bash
# Создание согласованной копии SQLite (VACUUM INTO + integrity_check; --force для перезаписи)
./akes backup --config /opt/akes/akes.yaml /opt/akes/data/backups/akes-snap.db

# Дополнительно скопируйте /opt/akes/data/attachments, /opt/akes/data/artifacts,
# /opt/akes/data/repositories, /opt/akes/akes.yaml и переменные окружения с секретами

# Восстановление (блокируется через akes.lock, если сервер запущен)
./akes restore --config /opt/akes/akes.yaml /opt/akes/data/backups/akes-snap.db
```
