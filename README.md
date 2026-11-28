# Tailbrowse

Приватный портал на Go для удалённых профилей Chromium. Nginx принимает HTTPS
в сети Tailscale. Аккаунт портала получает доступ к одному или нескольким
профилям. Каждый профиль запускает Chromium по первому подключению и хранит
куки, историю и закладки в своём Docker volume.

## Развёртывание

Понадобится выделенный Linux-сервер с Docker Compose, Nginx и Tailscale.
Если сервер находится в Нидерландах, браузеры по умолчанию используют его
публичный IP. Если нужен существующий нидерландский exit node, выбери его
на сервере с Tailbrowse командой `sudo tailscale set --exit-node=<IP или имя>`.
После запуска проверь видимый IP внутри удалённого Chromium.

1. Включи HTTPS Certificates в админке Tailscale. На сервере посмотри
   IPv4 через `tailscale ip -4` и полное имя узла через `tailscale status`.
2. Скопируй `.env.example` в `.env` и укажи фактический
   `TAILBROWSE_ORIGIN=https://имя-узла.имя-сети.ts.net`. Указывай адрес без
   завершающего слеша.
3. Запусти приложение и создай первый аккаунт. CLI попросит пароль
   в терминале. Повторный запуск команды для того же аккаунта заменяет
   пароль и список профилей и завершает прежние сессии портала.

   ```sh
   docker compose up -d --build
   docker compose exec portal tailbrowse user -login denis -profiles personal,work
   ```

4. Выпусти сертификат Tailscale для полного имени узла:

   ```sh
   sudo install -d -m 700 /etc/nginx/tailbrowse
   sudo tailscale cert \
     --cert-file=/etc/nginx/tailbrowse/tls.crt \
     --key-file=/etc/nginx/tailbrowse/tls.key \
     browser.example.ts.net
   ```

5. Скопируй [конфиг Nginx](deploy/nginx.conf) в
   `/etc/nginx/conf.d/tailbrowse.conf`, замени `TAILSCALE_IP` и
   `TAILSCALE_HOSTNAME` своими значениями. Если менял `TAILBROWSE_PORT`,
   обнови оба адреса `proxy_pass`. Проверь конфиг и перезагрузи Nginx:

   ```sh
   sudo nginx -t
   sudo systemctl reload nginx
   ```

Открой HTTPS-адрес портала на устройстве в той же сети Tailscale. Для
продления сертификата запускай ту же команду `tailscale cert` по расписанию
и перезагружай Nginx после успешного обновления.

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

- [Tailscale HTTPS certificates](https://tailscale.com/docs/how-to/set-up-https-certificates)
- [Tailscale exit nodes](https://tailscale.com/docs/features/exit-nodes/use)
