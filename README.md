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

Пример файла настроек: `internal/web/testdata/mockup.yaml`. Описание: `docs/spec.md`, этапы: `docs/plan.md`.
