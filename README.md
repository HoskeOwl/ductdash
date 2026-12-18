# ductdash
small self hosted homepage + monitoring

## Запуск

```sh
CGO_ENABLED=0 go build ./cmd/homewatch
export HOMEWATCH_DATA=./data            # база homewatch.db и свои иконки
./homewatch import backup.yaml          # --mode=merge (по умолчанию) или replace
./homewatch serve                       # http://localhost:8080, -dev читает шаблоны с диска
./homewatch export > backup.yaml
```

Пример файла настроек: `internal/web/testdata/mockup.yaml` (карточки) и `internal/web/testdata/status.yaml` (пробы).

Мониторинг: `/status`. Пробы из настроек запускаются при старте `serve`, статусы приходят по SSE (`/events`) и сохраняются в базе, после рестарта восстанавливаются. Описание: `docs/spec.md`, этапы: `docs/plan.md`.

## Уведомления в Telegram

```sh
export HOMEWATCH_TG_URL='telegram://TOKEN@telegram?chats=123456789'
```

В YAML добавьте канал с `url: env:HOMEWATCH_TG_URL`, группу с этим каналом и укажите группу в `notify` пробы. Полный пример с тихими часами и напоминаниями: раздел «Импорт и экспорт в YAML» в `docs/spec.md`. После импорта перезапустите `serve`. Если канал не работает, на `/status` появится баннер, причина пишется в лог без токена.
