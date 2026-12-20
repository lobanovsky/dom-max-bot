# MAX-бот ТСН «МР17дом1»

Отдельный Go-сервис отправляет в личный диалог MAX уведомления о новых объявлениях, заявках от жителей и новых заявках на доступ во двор и паркинг. События создаются в transactional outbox `dom-backend` в той же транзакции, что и заявки или объявления, а затем доставляются боту с повторами.

## Запуск локально

```sh
cp .env.example .env
go run ./cmd/maxbot
```

Для локального запуска задайте `BOT_INTERNAL_TOKEN`. Чтобы получать реальные события MAX, также нужны действующий токен бота, HTTPS webhook и секрет привязки чата.

## Конфигурация

| Переменная | Назначение |
| --- | --- |
| `MAX_BOT_TOKEN` | Токен MAX; секрет |
| `MAX_WEBHOOK_URL` | Публичный HTTPS адрес webhook |
| `MAX_WEBHOOK_SECRET` | Секрет проверки входящих webhook-запросов |
| `BOT_INTERNAL_TOKEN` | Общий секрет между `dom-backend` и ботом |
| `BOT_BINDING_CODE` | Одноразовый код привязки единственного получателя |
| `DOM_ADMIN_URL` | Адрес админки для ссылок в уведомлениях |
| `BOT_STATE_FILE` | Файл привязанного пользователя и обработанных ID событий; по умолчанию `/data/state.json` |
| `HTTP_ADDR` | Адрес HTTP-сервера; по умолчанию `:8080` |

Пользователь начинает диалог с ботом и отправляет одноразовый код. Привязка и список последних обработанных идентификаторов хранятся в Docker volume, секреты — только в окружении контейнера/GitHub Actions Secrets.

## Сервер и GitHub Actions

Сервис разворачивается в `/home/mr17dom1/projects/dom/dom-max-bot`; публичный адрес webhook — `https://max-bot.mr17dom1.ru/webhook`. На сервере заранее должны существовать Docker-сети `dom-network` и `housekpr-network`, а DNS поддомена должен указывать на сервер.

Workflow проверяет форматирование, `go vet`, собирает и публикует образ в GHCR. Для автоматического деплоя установите repository variable `DOM_MAX_BOT_DEPLOY_ENABLED=true` и secrets `MAX_BOT_TOKEN`, `MAX_WEBHOOK_SECRET`, `BOT_INTERNAL_TOKEN`, `BOT_BINDING_CODE`, `DEPLOY_HOST_IP`, `DEPLOY_HOST_PORT`, `DEPLOY_HOST_USERNAME`, `DEPLOY_HOST_KEY`. Package GHCR нужно сделать публичным, если сервер будет скачивать его без авторизации.

В `dom-backend` установите тот же `BOT_INTERNAL_TOKEN` и задайте `BOT_NOTIFICATION_URL=http://dom-max-bot:8080/internal/notifications`. До настройки этих параметров backend сохраняет заявки без попыток отправки MAX-уведомлений.

Не добавляйте токены, коды и пользовательские данные в Git.

Для локальной работы секреты лежат в `private/.env`, параметры Actions-деплоя — в `private/deploy.env`, приватный SSH-ключ — в `private/deploy_key`. Каталог `private/` исключён и из Git, и из Docker build context. Production-деплой читает значения из GitHub Secrets.

Образ добавляет в системное хранилище Russian Trusted Root CA и Russian Trusted Sub CA, чтобы Go-клиент мог проверять TLS-сертификат API MAX. Сертификаты скачаны с официального источника [gu-st.ru](https://gu-st.ru/content/lending/).
