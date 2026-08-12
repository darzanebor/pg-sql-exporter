# PG SQL Exporter

Экспортер метрик из PostgreSQL в Prometheus. Выполняет произвольные SQL-запросы по расписанию и отдаёт результаты в виде Prometheus-метрик через HTTP.

## Возможности

- 🔄 Выполнение SQL-запросов по расписанию с настраиваемым интервалом
- 🗄️ Подключение к нескольким базам данных в одном кластере PostgreSQL
- 📊 Отдача метрик через HTTP endpoint `/metrics`
- 🔁 Автоматический реконнект к БД с настраиваемым connection pool
- 🔒 Поддержка SSL/TLS, самоподписанных сертификатов, проверки strict-verify нет
- 🏥 Health/Readiness пробы для Kubernetes
- 📝 Структурированное логирование (zap)
- ⏱️ Graceful shutdown

## Быстрый старт

### 1. Установка зависимостей

```bash
go mod tidy
```

### 2. Настройка переменных окружения

```bash
export PG_HOST="host:port"
export PG_USER="username"
export PG_PASSWD="password"
export SQL_METRICS_CONFIG="
- name: stock_request_batch_new
  sql: select count(*) from stock.stock_request_batch where request_batch_status = 'NEW'
  interval: 1h
  type: counter
  database: mpa_content_price_stock
"
```

### 3. Запуск

```bash
go run main.go
```

Метрики будут доступны по адресу: http://localhost:5000/metrics

## Конфигурация

### Переменные окружения

| Переменная | Обязательная | По умолчанию | Описание |
|------------|:------------:|:------------:|----------|
| `PG_HOST` | ✅ | — | Хост PostgreSQL |
| `PG_USER` | ✅ | — | Пользователь PostgreSQL |
| `PG_PASSWD` | ✅ | — | Пароль PostgreSQL |
| `PG_MAX_CONNS` | ❌ | `10` | Максимальное количество соединений в пуле |
| `PG_MIN_CONNS` | ❌ | `2` | Минимальное количество соединений в пуле |
| `PG_MAX_CONN_LIFETIME` | ❌ | `1800` | Максимальное время жизни соединения (сек) |
| `PG_MAX_CONN_IDLE_TIME` | ❌ | `300` | Максимальное время простоя соединения (сек) |
| `PG_HEALTH_CHECK_PERIOD` | ❌ | `30` | Период проверки здоровья соединений (сек) |
| `PG_SQL_REQ_TIMEOUT` | ❌ | `120` | Таймаут выполнения SQL-запроса (сек) |
| `SQL_METRICS_CONFIG` | ✅ | — | YAML-конфигурация метрик |
| `LOG_LEVEL` | ❌ | `info` | Уровень логирования (`debug`, `info`, `warn`, `error`) |

### Формат SQL_METRICS_CONFIG

Конфигурация передаётся в виде YAML-документа. Каждая метрика описывается следующим образом:

```yaml
- name: stock_request_batch_new           # Имя метрики (используется в лейбле)
  sql: |                                   # SQL-запрос (должен возвращать ОДНО число)
    SELECT count(*)
    FROM stock.stock_request_batch
    WHERE request_batch_status = 'NEW'
  interval: 1h                             # Интервал выполнения (1h, 30m, 60s)
  type: counter                            # Тип (counter/gauge)
  database: mpa_content_price_stock        # Имя базы данных
```

### Полный пример конфигурации

```bash
export SQL_METRICS_CONFIG="
- name: stock_request_batch_new
  sql: select count(*) from stock.stock_request_batch where request_batch_status = 'NEW'
  interval: 1h
  type: counter
  database: mpa_content_price_stock
- name: stock_avg_process_time_seconds
  sql: |
    SELECT COALESCE(
      EXTRACT(EPOCH FROM AVG(update_date - creation_date))::bigint,
      0
    ) AS avg_process_time_sec
    FROM stock.stock_request_batch
    WHERE update_date IS NOT NULL
    AND creation_date >= now() - interval '1 hour'
  interval: 1h
  type: counter
  database: mpa_content_price_stock
"
```

> ⚠️ **Важно:** SQL-запрос должен возвращать **ровно одно число** (одна строка, одна колонка). Результат сканируется в `int64`.

## HTTP Endpoints

| Endpoint | Описание |
|----------|----------|
| `GET /metrics` | Prometheus-метрики |
| `GET /healthz` | Liveness probe (сервис жив) |
| `GET /readyz` | Readiness probe (БД доступны) |

## Prometheus-метрики

Экспортер отдаёт следующие метрики:

```
# HELP database_pg_countable_requests Значение из SQL-запроса
# TYPE database_pg_countable_requests gauge
database_pg_countable_requests{name="stock_request_batch_new",interval="3600s"} 29

# HELP database_pg_query_duration_seconds Время выполнения SQL-запроса
# TYPE database_pg_query_duration_seconds histogram
database_pg_query_duration_seconds_bucket{name="stock_request_batch_new",database="mpa_content_price_stock",le="1"} 0

# HELP database_pg_query_errors_total Количество ошибок при выполнении запросов
# TYPE database_pg_query_errors_total counter
database_pg_query_errors_total{name="stock_request_batch_new",database="mpa_content_price_stock"} 0
```

## Примеры SQL-запросов

### Количество записей со статусом NEW

```sql
SELECT count(*)
FROM stock.stock_request_batch
WHERE request_batch_status = 'NEW'
```

### Среднее время обработки за последний час (в секундах)

```sql
SELECT COALESCE(
    EXTRACT(EPOCH FROM AVG(update_date - creation_date))::bigint,
    0
)
FROM stock.stock_request_batch
WHERE update_date IS NOT NULL
  AND creation_date >= now() - interval '1 hour'
```

### Количество активных пользователей

```sql
SELECT count(DISTINCT user_id)
FROM user_sessions
WHERE last_activity >= now() - interval '5 minutes'
```

## Kubernetes

### Пример Deployment

```yaml
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: pg-exporter-config
  namespace: your-namespace
  labels:
    app: pg-sql-exporter
data:
  metrics: |
    - name: stock_request_batch_new
      sql: select count(*) from stock.stock_request_batch where request_batch_status = 'NEW'
      interval: 1h
      type: counter
      database: mpa_content_price_stock
    - name: stock_avg_process_time_seconds
      sql: |
        SELECT COALESCE(
          EXTRACT(EPOCH FROM AVG(update_date - creation_date))::bigint,
          0
        ) AS avg_process_time_sec
        FROM stock.stock_request_batch
        WHERE update_date IS NOT NULL
        AND creation_date >= now() - interval '1 hour'
      interval: 1h
      type: counter
      database: mpa_content_price_stock
    - name: active_users_count
      sql: |
        SELECT count(DISTINCT user_id)
        FROM user_sessions
        WHERE last_activity >= now() - interval '5 minutes'
      interval: 5m
      type: gauge
      database: mpa_content_price_stock
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: pg-sql-exporter
spec:
  replicas: 1
  selector:
    matchLabels:
      app: pg-sql-exporter
  template:
    metadata:
      labels:
        app: pg-sql-exporter
      annotations:
        prometheus.io/scrape: "true"
        prometheus.io/port: "5000"
        prometheus.io/path: "/metrics"
    spec:
      imagePullSecrets:
        - name: registry-secret
      containers:
      - name: pg-sql-exporter
        image: your-registry/pg-sql-exporter:latest
        ports:
        - containerPort: 5000
        livenessProbe:
          httpGet:
            path: /healthz
            port: 5000
          initialDelaySeconds: 5
          periodSeconds: 10
        readinessProbe:
          httpGet:
            path: /readyz
            port: 5000
          initialDelaySeconds: 10
          periodSeconds: 5
        env:
        - name: PG_HOST
          valueFrom:
            secretKeyRef:
              name: pg-credentials
              key: host
        - name: PG_USER
          valueFrom:
            secretKeyRef:
              name: pg-credentials
              key: user
        - name: PG_PASSWD
          valueFrom:
            secretKeyRef:
              name: pg-credentials
              key: password
        - name: SQL_METRICS_CONFIG
          valueFrom:
            configMapKeyRef:
              name: pg-exporter-config
              key: metrics
```

### Пример Service и ServiceMonitor

```yaml
---
apiVersion: v1
kind: Service
metadata:
  name: pg-sql-exporter
  labels:
    app: pg-sql-exporter
spec:
  selector:
    app: pg-sql-exporter
  ports:
  - name: http
    port: 5000
    targetPort: 5000
---
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: pg-sql-exporter
  namespace: your-namespace
  labels:
    app: pg-sql-exporter
spec:
  selector:
    matchLabels:
      app: pg-sql-exporter  # Должно совпадать с лейблами Service
  endpoints:
    - port: http
      path: /metrics
      interval: 30s
      scrapeTimeout: 10s
      honorLabels: true
```

## Локальная разработка

```bash
# Запуск с отладочными логами
LOG_LEVEL=debug go run main.go

# Проверка метрик
curl http://localhost:5000/metrics

# Проверка health probes
curl http://localhost:5000/healthz
curl http://localhost:5000/readyz
```

## Требования

- Go 1.26+
- PostgreSQL 11+
- Доступ к целевым базам данных по сети

## Лицензия

MIT