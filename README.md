# Tailbrowse

Открой сайт Tailbrowse в обычном браузере, войди в аккаунт и выбери профиль.
Внутри страницы откроется Chromium, запущенный на сервере. Он открывает
внутренние сайты через Tailscale на сервере. На устройстве пользователя
достаточно браузера. Каждый профиль хранит куки, историю и закладки в своём
Docker volume.

## Развёртывание

Понадобится Linux-сервер с Docker Compose, Nginx и активным Tailscale
в режиме ядра (`tailscale0`). Funnel публикует HTTPS-адрес в интернете.
Портал проверяет логин, пароль и доступ к профилю, в том числе при
подключении к экрану Chromium. Nginx и Go слушают на loopback сервера,
а экран каждого профиля доступен порталу через Unix-сокет.

1. Включи MagicDNS и HTTPS Certificates в админке Tailscale. В политике
   tailnet разреши Funnel для узла Tailbrowse. Полное имя узла можно
   узнать через `tailscale status --json` в поле `Self.DNSName`.
2. Скопируй `.env.example` в `.env` и укажи
   `TAILBROWSE_ORIGIN=https://имя-узла.имя-сети.ts.net`. Указывай адрес без
   завершающей точки в имени узла и без завершающего слеша.
3. Запусти приложение и создай первый аккаунт. CLI попросит пароль
   в терминале. Повторный запуск команды для того же аккаунта заменяет
   пароль и список профилей и завершает прежние сессии портала.

   ```sh
   docker compose up -d --build
   docker compose exec portal tailbrowse user -login denis -profiles personal,work
   ```

4. Установи [конфиг Nginx](deploy/nginx.conf) в
   `/etc/nginx/conf.d/tailbrowse.conf`, заменив прежний конфиг Tailbrowse,
   если он был установлен. Подставь полное имя узла вместо `TAILSCALE_HOSTNAME`.
   Если менял `TAILBROWSE_PORT`, обнови адреса `proxy_pass`.

   ```sh
   sudo nginx -t
   sudo systemctl reload nginx
   ```

5. Опубликуй сайт через Funnel. Он выпускает и продлевает сертификат.

   ```sh
   sudo tailscale funnel --bg --https=443 http://127.0.0.1:8081
   tailscale funnel status
   ```

### Сеть удалённого браузера

Контейнеры Chromium используют отдельные Docker bridge-сети и маршруты
Linux-сервера. Разреши этому серверу доступ к нужным сайтам в политике
tailnet. Для сайтов за subnet router включи на сервере `sudo tailscale set
--accept-routes=true` и проверь, что их подсети не пересекаются с Docker-сетями.

Chromium использует DNS контейнера. По умолчанию Docker сначала обращается
к `100.100.100.100` (MagicDNS), затем к `TAILBROWSE_FALLBACK_DNS`, если первый
резолвер недоступен или возвращает ошибку сервера. Адреса обоих резолверов
можно задать в `.env`. Для MagicDNS используй полное имя внутреннего узла.

По умолчанию публичные сайты видят IP сервера. Если весь интернет-трафик
Chromium должен выходить через Tailscale, выбери одобренный exit node
на сервере командой `sudo tailscale set --exit-node=<IP-или-имя>`.

Для проверки открой HTTPS-адрес портала с устройства без Tailscale,
войди и открой внутренний сайт по имени в адресной строке удалённого
Chromium. Если включил exit node, проверь публичный IP в том же Chromium.

## Профили

В [profiles.json](profiles.json) уже объявлены `personal` и `work`.
Для нового профиля добавь ID и название в JSON, а в [compose.yaml](compose.yaml)
добавь браузерный сервис по образцу `work`, постоянное имя хоста, свою сеть,
volume с данными и volume с Unix-сокетом. Подключи этот сокет к порталу только для чтения в
`/profiles/<id>`. Пересоздай сервисы через `docker compose up -d`, перезапусти
портал для чтения нового списка и выдай пользователю доступ командой `user`.

Два подключения к одному профилю видят тот же Chromium. Назначай один профиль
нескольким аккаунтам, если нужен общий рабочий стол и общие сессии сайтов.
Для резервной копии нужны volume базы `accounts` и volumes данных профилей.

Chromium работает от непривилегированного пользователя с песочницей на
Linux user namespaces. Хост должен разрешать пользовательские пространства
имён. Профиль seccomp основан на [Playwright v1.64.1](https://github.com/microsoft/playwright/blob/v1.64.1/utils/docker/seccomp_profile.json)
под Apache 2.0. В Tailbrowse вызов `chroot` разрешён фильтром seccomp,
а ядро проверяет capability внутри пространства имён Chromium. Контейнер
запускается с `cap_drop: [ALL]`. [Текст лицензии](deploy/chromium-seccomp.LICENSE).

## Сборка и релизы

На каждый push workflow **Build and release** запускает тесты, собирает
статический бинарник для Linux amd64 и прикладывает `tailbrowse` и
`tailbrowse.sha256` как артефакт `tailbrowse-linux-amd64`.

После обновления `main` workflow автоматически публикует GitHub Release
из успешно проверенного коммита. Версия начинается с `v0.1.0`, далее
увеличивается patch-версия последнего тега из истории `main`. Занятые имена
тегов пропускаются. В релиз входят бинарник, контрольная сумма SHA-256
и заголовки коммитов с предыдущего тега. Повторный запуск для того же коммита
использует существующий тег. При нескольких быстрых мерджах публикация ждёт
успешной сборки актуального коммита `main`.

Чтобы задать версию вручную, открой **Actions → Build and release → Run workflow**,
выбери `main` и введи тег. Можно также отправить тег `vX.Y.Z`, указывающий
на коммит из `main`.

Локально тот же комплект собирает `./scripts/build.sh` на Linux amd64 с Go
и C-компилятором. Файлы появятся в `dist/`. После скачивания проверяй
целостность командой `sha256sum -c tailbrowse.sha256` и выставляй право на
запуск командой `chmod +x tailbrowse`.

- [Tailscale Funnel](https://tailscale.com/docs/features/tailscale-funnel)
- [Tailscale MagicDNS](https://tailscale.com/docs/features/magicdns)
- [Tailscale exit nodes](https://tailscale.com/docs/features/exit-nodes/use)
