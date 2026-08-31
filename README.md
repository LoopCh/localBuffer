# localBuffer

Общий буфер обмена для ваших устройств. Кинул файл, текст или скриншот на одном
компьютере — на другом он появился сам, без обновления страницы.

Один бинарник со встроенным веб-интерфейсом, никаких зависимостей, никакой базы
данных. Работает локально в домашней сети и одинаково хорошо разворачивается на
VPS.

![Интерфейс localBuffer](docs/screenshot.png)

## Что умеет

- **Текст, файлы, картинки, видео, аудио** — всё в одной ленте.
- **Мгновенная синхронизация** между устройствами через Server-Sent Events.
  Открытые вкладки обновляются сами.
- **Ctrl+V в любом месте страницы** отправляет содержимое буфера обмена, включая
  скриншоты. Ctrl+Enter отправляет набранный текст.
- **Drag & drop** файлов в любую точку окна, прогресс по каждому файлу.
- **QR-код** с адресом комнаты — навёл телефон и открыл. Можно приложить
  одноразовый токен доступа, чтобы не вводить пароль на телефоне.
- **Комнаты** (`/r/work`, `/r/photos`) — независимые буферы на одном сервере.
- **Превью** картинок, плеер для видео и аудио, подсветка ссылок в тексте.
- **Скачать всё архивом** одной кнопкой.
- **Автоочистка**: TTL, лимит по числу элементов и по занятому месту. Нужное
  можно закрепить булавкой — оно переживёт очистку.
- **Пароль** (опционально), сессии на HMAC-подписи, ограничение перебора.
- **Тёмная и светлая тема**, мобильная вёрстка, PWA-манифест.
- **CLI-клиент** `lb` для терминала и обычный `curl`-совместимый API.

## Быстрый старт

### Локально

```bash
go run . -addr :8080 -data ./data
# → http://localhost:8080
```

Или через Make:

```bash
make build && ./localbuffer      # собрать и запустить
make dev                         # UI из web/ без пересборки при правках
make test                        # тесты
```

Сервер при старте печатает все адреса, по которым он доступен, включая адрес в
локальной сети — его и открывайте на втором устройстве:

```
localBuffer 1.0.0 listening on [::]:8080
  → http://localhost:8080
  → http://192.168.1.15:8080
```

### Docker

```bash
docker compose up -d             # → http://localhost:8080
```

## Развёртывание на VPS

### Вариант 1 — Docker Compose с HTTPS (рекомендуется)

Направьте A-запись домена на сервер и запустите:

```bash
cat > .env <<EOF
LB_DOMAIN=buffer.example.com
LB_PASSWORD=$(openssl rand -base64 18)
EOF

docker compose -f docker-compose.tls.yml up -d
```

Caddy сам получит сертификат Let's Encrypt и будет держать HTTPS. Приложение
наружу не смотрит — только через прокси. Пароль лежит в `.env`.

### Вариант 2 — systemd без Docker

```bash
git clone <repo> && cd localBuffer
sudo ./deploy/install.sh
```

Скрипт соберёт бинарник, заведёт системного пользователя, создаст
`/etc/localbuffer/localbuffer.env` со сгенерированным паролем, включит сервис и
напечатает адрес и пароль. Повторный запуск обновляет бинарник, не трогая данные
и конфиг.

```bash
journalctl -u localbuffer -f          # логи
systemctl restart localbuffer         # после правки конфига
```

Юнит уже ужат по правам: без capabilities, `ProtectSystem=strict`, доступ на
запись только в `/var/lib/localbuffer`.

### Вариант 3 — у вас уже развёрнут свой Caddy

`docker-compose.tls.yml` использовать **не нужно**: он поднимает собственный
Caddy и займёт порты 80/443, которые уже заняты вашим. Запускайте только само
приложение и добавьте сайт в существующий `Caddyfile`.

**1. Поднимите приложение только на localhost.**

Docker:

```bash
echo "LB_BIND=127.0.0.1" >> .env
echo "LB_PASSWORD=$(openssl rand -base64 18)" >> .env
echo "LB_TRUST_PROXY=true" >> .env
echo "LB_BASE_URL=https://buffer.example.com" >> .env
docker compose up -d
```

systemd (`/etc/localbuffer/localbuffer.env`):

```
LB_ADDR=127.0.0.1:8080
LB_TRUST_PROXY=true
LB_BASE_URL=https://buffer.example.com
```

**2. Добавьте блок в свой `Caddyfile`:**

```caddyfile
buffer.example.com {
	encode zstd gzip
	reverse_proxy 127.0.0.1:8080
	request_body {
		max_size 1GB
	}
}
```

Если ваш Caddy сам живёт в Docker, подключите его к сети приложения и
проксируйте на `localbuffer:8080` вместо `127.0.0.1:8080`.

```bash
caddy validate --config /etc/caddy/Caddyfile
systemctl reload caddy      # или: docker exec caddy caddy reload -c /etc/caddy/Caddyfile
```

**Что важно не забыть:**

- `LB_TRUST_PROXY=true` — иначе сервер будет видеть IP прокси вместо реального
  и ограничение перебора пароля станет общим на всех, а cookie сессии не
  получит флаг `Secure`.
- `LB_BASE_URL=https://…` — иначе QR-код и кнопка «поделиться» дадут внутренний
  адрес вроде `http://172.18.0.3:8080`, который не откроется с телефона.
- `request_body max_size` — у Caddy по умолчанию лимита нет, но если вы
  выставили его глобально, поднимите до значения `LB_MAX_UPLOAD`.
- **SSE менять не нужно**: Caddy сам отключает буферизацию для
  `text/event-stream`, живые обновления работают из коробки. Приложение
  дополнительно шлёт `X-Accel-Buffering: no` — это подхватывает nginx.
- Порт приложения после этого не должен быть доступен снаружи: `LB_BIND` или
  `LB_ADDR=127.0.0.1:8080` плюс закрытый в фаерволе 8080.

<details>
<summary>То же самое на nginx</summary>

```nginx
server {
    server_name buffer.example.com;
    listen 443 ssl http2;

    client_max_body_size 1G;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # Обязательно для живых обновлений и больших загрузок.
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 1h;
    }
}
```

</details>

> Без `LB_PASSWORD` сервер, доступный из интернета, открыт всем. При запуске он
> об этом предупреждает в логе.

## Настройки

Каждый флаг дублируется переменной окружения.

| Флаг | Переменная | По умолчанию | Что делает |
|---|---|---|---|
| `-addr` | `LB_ADDR` | `:8080` | Адрес прослушивания |
| `-data` | `LB_DATA` | `./data` | Каталог с индексом и файлами |
| `-password` | `LB_PASSWORD` | — | Пароль доступа (пусто = без пароля) |
| `-ttl` | `LB_TTL` | `24h` | Срок жизни элементов, `0` — вечно. Понимает `7d` |
| `-max-upload` | `LB_MAX_UPLOAD` | `1GiB` | Лимит одной загрузки |
| `-max-items` | `LB_MAX_ITEMS` | `200` | Лимит элементов в комнате |
| `-quota` | `LB_QUOTA` | `5GiB` | Общий лимит места под файлы |
| `-base-url` | `LB_BASE_URL` | автоопределение | Публичный адрес для QR и ссылок |
| `-trust-proxy` | `LB_TRUST_PROXY` | `false` | Доверять `X-Forwarded-*` |
| `-web` | `LB_WEB` | — | Отдавать UI из каталога (для разработки) |

При превышении лимитов вытесняются самые старые незакреплённые элементы.

## CLI

`scripts/lb` — клиент на чистой стандартной библиотеке Python 3.

```bash
sudo install -m 0755 scripts/lb /usr/local/bin/lb

mkdir -p ~/.config/localbuffer
cat > ~/.config/localbuffer/config <<EOF
LB_URL=https://buffer.example.com
LB_PASSWORD=hunter2
EOF
```

```bash
lb push report.pdf photo.jpg      # загрузить файлы
git log -1 | lb send              # отправить текст из пайпа
lb send "заметка на потом"
lb ls                             # что лежит в комнате
lb get 1                          # напечатать верхний элемент
lb pull all                       # скачать всё в текущий каталог
lb rm 2 ; lb clear
lb -r work push notes.md          # другая комната
```

## HTTP API

Пароль передаётся заголовком `X-Auth-Password`, `Authorization: Bearer <пароль>`
или через cookie после `/api/login`.

```bash
B=http://localhost:8080

# текст
curl -X POST "$B/api/items?room=main" -H 'Content-Type: application/json' \
     -d '{"text":"привет"}'

# текст из пайпа
echo "сборка 42 готова" | curl -X POST "$B/api/items" \
     -H 'Content-Type: text/plain' --data-binary @-

# файл
curl -F "file=@photo.jpg" "$B/api/items?room=main&from=laptop"

# файл без multipart
curl -X POST "$B/api/items" -H 'X-Filename: dump.sql' --data-binary @dump.sql

# посмотреть и скачать
curl "$B/api/items?room=main"
curl -O -J "$B/api/items/<id>/raw?dl=1"
curl -o room.zip "$B/api/rooms/main/zip"
```

| Метод и путь | Назначение |
|---|---|
| `GET /api/config` | Параметры сервера и статус авторизации |
| `POST /api/login` · `POST /api/logout` | Сессия |
| `GET /api/items?room=` | Список элементов комнаты |
| `POST /api/items?room=` | Добавить текст или файлы |
| `GET /api/items/{id}/raw?dl=1` | Содержимое, `dl=1` — принудительно скачать |
| `DELETE /api/items/{id}` | Удалить |
| `POST /api/items/{id}/pin` | Закрепить / открепить |
| `GET /api/rooms` | Комнаты с активностью |
| `POST /api/rooms/{room}/clear` | Очистить (закреплённое остаётся) |
| `GET /api/rooms/{room}/zip` | Архив всей комнаты |
| `GET /api/events?room=` | Поток обновлений (SSE) |
| `GET /api/share?room=&token=` | Ссылки для другого устройства |
| `GET /api/qr?text=` | QR-код в PNG |
| `GET /healthz` | Проверка живости |

При загрузке multipart поля `room`, `from` и `text` должны идти **до** файлов:
запрос обрабатывается потоком и не буферизуется целиком.

## Как устроено

```
main.go                встраивание web/, флаги, janitor, graceful shutdown
internal/config        разбор флагов и LB_* переменных
internal/store         элементы: индекс в памяти + JSON на диске, файлы блобами
internal/server        HTTP API, SSE-хаб, авторизация, безопасность заголовков
web/                   интерфейс: HTML + CSS + один JS-файл, без сборки
```

Метаданные лежат в `data/index.json` (атомарная перезапись), содержимое файлов —
в `data/blobs/<id>`. Данных немного по определению (это буфер, а не архив),
поэтому база не нужна: бэкап — это `cp -r data`, а переезд на другой сервер —
копирование каталога.

Обновления рассылаются через SSE: на каждое изменение подписчики комнаты
получают её текущее состояние целиком. Никаких diff-ов, а значит нечему
рассинхронизироваться; вкладка, вернувшаяся из сна, тоже подтягивает состояние.

## Безопасность

- Пароль сверяется за постоянное время, сессии — HMAC-SHA256 с ключом из
  `data/secret.key`. Перебор ограничен ~1 попыткой в секунду на IP.
- Файлы пользователей никогда не исполняются в источнике приложения: всё, кроме
  заведомо безопасных типов (картинки, видео, аудио, PDF), отдаётся как
  вложение, ответы помечены `Content-Security-Policy: sandbox` и `nosniff`.
  SVG намеренно считается небезопасным.
- Имена файлов очищаются от путей и управляющих символов.
- Интерфейс не вставляет текст через `innerHTML` — только текстовые узлы DOM.
- На саму страницу выставлен строгий CSP: ни одного внешнего запроса.
- Токен из QR-ссылки обменивается на cookie и убирается из адресной строки.

## Разработка

```bash
make dev      # сервер с UI из web/, правки видны после перезагрузки страницы
make check    # gofmt + go vet + go test -race
make release  # сборка под linux/darwin/windows, amd64 и arm64 в dist/
```

Тесты покрывают хранилище (TTL, лимиты, вытеснение, восстановление после
падения), API (загрузка, скачивание, комнаты, zip, лимиты), живой SSE-поток и
авторизацию с ограничением перебора.
