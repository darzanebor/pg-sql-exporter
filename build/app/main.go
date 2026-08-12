package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"pg-sql-exporter/pkg/logger"
	"sync"
	"syscall"
	"time"

	"github.com/ilyakaznacheev/cleanenv"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"gopkg.in/yaml.v3"
)

var cfg config
var metrics []Metric

// Значение метрики (Gauge)
var pgCounterMetrics = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Namespace: "com_database",
	Subsystem: "pg",
	Name:      "countable_requests",
	Help:      "Текущее целочисленное значение",
}, []string{"name", "interval"})

// Время выполнения запроса (Histogram)
var pgQueryDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Namespace: "com_database",
	Subsystem: "pg",
	Name:      "query_duration_seconds",
	Help:      "Время выполнения SQL запроса",
	Buckets:   []float64{0.01, 0.05, 0.1, 0.5, 1, 2, 5, 10, 30, 60},
}, []string{"name", "database"})

// Количество ошибок (Counter)
var pgQueryErrors = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "com_database",
	Subsystem: "pg",
	Name:      "query_errors_total",
	Help:      "Общее количество ошибок",
}, []string{"name", "database"})

type config struct {
	// Настройки подключения к PG
	PgHost   string `env:"PG_HOST"`
	PgUser   string `env:"PG_USER"`
	PgPasswd string `env:"PG_PASSWD"`
	// Настройки пула
	PgMaxConns          int `env:"PG_MAX_CONNS" env-default:"10"`
	PgMinConns          int `env:"PG_MIN_CONNS" env-default:"2"`
	PgMaxConnLifetime   int `env:"PG_MAX_CONN_LIFETIME" env-default:"1800"` // секунды
	PgMaxConnIdleTime   int `env:"PG_MAX_CONN_IDLE_TIME" env-default:"300"` // секунды
	PgHealthCheckPeriod int `env:"PG_HEALTH_CHECK_PERIOD" env-default:"30"` // секунды
	PgReqTimeout        int `env:"PG_SQL_REQ_TIMEOUT" env-default:"120"`
	// Настройки метрик
	SqlMetricsConfig string `env:"SQL_METRICS_CONFIG" env-default:""`
}

type rawMetric struct {
	Name     string `yaml:"name"`
	Type     string `yaml:"type"`
	SQL      string `yaml:"sql"`
	Database string `yaml:"database"`
	Interval string `yaml:"interval"` // интервал в конфиге с указанием что за единицы s,m,h
}

type Metric struct {
	Name      string
	Type      string
	SQL       string
	Database  string
	Interval  int64 // интервал в секундах
	NextRun   int64 // unix timestamp
	CreatedAt int64 // время создания метрики
}

// PoolManager управляет пулами для разных БД
type PoolManager struct {
	mu    sync.RWMutex
	pools map[string]*pgxpool.Pool
	cfg   config
}

func NewPoolManager(cfg config) *PoolManager {
	return &PoolManager{
		pools: make(map[string]*pgxpool.Pool),
		cfg:   cfg,
	}
}

// Читаем переменные окружения
func initConfig() {
	err := cleanenv.ReadEnv(&cfg)
	if err != nil {
		logger.Logger.Fatal("Error in reading config form env")
	}
}

// Парсим конфиг для сбора метрик
func parseSqlMetricsConfig() {
	if cfg.SqlMetricsConfig == "" {
		logger.Logger.Fatal("Переменная окружения SCRAPE_CONFIG не установлена или пуста")
	}
	var rawMetrics []rawMetric
	err := yaml.Unmarshal([]byte(cfg.SqlMetricsConfig), &rawMetrics)
	if err != nil {
		log.Fatalf("Ошибка парсинга YAML: %v", err)
	}

	for _, rm := range rawMetrics {
		nowUnix := time.Now().Unix()
		duration, err := time.ParseDuration(rm.Interval)
		if err != nil {
			logger.Info("Ошибка парсинга интервала '%s' для метрики %s: %v", rm.Interval, rm.Name, err)
			continue
		}
		intervalSec := int64(duration.Seconds())
		m := Metric{
			Name:      rm.Name,
			Type:      rm.Type,
			SQL:       rm.SQL,
			Database:  rm.Database,
			Interval:  intervalSec,
			NextRun:   int64(nowUnix),
			CreatedAt: int64(nowUnix),
		}
		metrics = append(metrics, m)
	}
}

func (pm *PoolManager) GetPool(database string) (*pgxpool.Pool, error) {
	pm.mu.RLock()
	pool, exists := pm.pools[database]
	pm.mu.RUnlock()

	if exists {
		return pool, nil
	}

	pm.mu.Lock()
	defer pm.mu.Unlock()

	if pool, exists = pm.pools[database]; exists {
		return pool, nil
	}

	ctx := context.Background()

	// Создаём новый пул
	dsn := fmt.Sprintf(
		"postgres://%s:%s@%s/%s",
		url.QueryEscape(pm.cfg.PgUser),
		url.QueryEscape(pm.cfg.PgPasswd),
		pm.cfg.PgHost,
		database,
	)

	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("ошибка парсинга DSN: %w", err)
	}

	// Отключаем prepared statements на уровне пула
	poolConfig.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	// Применяем настройки из конфига
	poolConfig.MaxConns = int32(pm.cfg.PgMaxConns)
	poolConfig.MinConns = int32(pm.cfg.PgMinConns)
	poolConfig.MaxConnLifetime = time.Duration(pm.cfg.PgMaxConnLifetime) * time.Second
	poolConfig.MaxConnIdleTime = time.Duration(pm.cfg.PgMaxConnIdleTime) * time.Second
	poolConfig.HealthCheckPeriod = time.Duration(pm.cfg.PgHealthCheckPeriod) * time.Second

	var beforeConnect sync.Once
	var afterConnect sync.Once

	poolConfig.BeforeConnect = func(ctx context.Context, cfg *pgx.ConnConfig) error {
		beforeConnect.Do(func() {
			logger.Info("🔌 Подключение к БД %s (%s)", database, pm.cfg.PgHost)
		})
		return nil
	}

	poolConfig.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		afterConnect.Do(func() {
			logger.Info("✅ Успешное подключение к БД %s", database)
		})
		_, err := conn.Exec(ctx, "SET application_name = 'pg-sql-exporter'")
		return err
	}

	// TLS
	poolConfig.ConnConfig.TLSConfig = &tls.Config{
		InsecureSkipVerify: true,
	}

	pool, err = pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("ошибка создания пула для %s: %w", database, err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("не удалось пингануть БД %s: %w", database, err)
	}

	pm.pools[database] = pool
	logger.Info("✅ Создан пул для БД %q (max_conns=%d, min_conns=%d)",
		database, pm.cfg.PgMaxConns, pm.cfg.PgMinConns)
	return pool, nil
}

// CloseAll закрывает все пулы
func (pm *PoolManager) CloseAll() {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	for db, pool := range pm.pools {
		pool.Close()
		log.Printf("🔌 Закрыт пул для БД %q", db)
	}
	pm.pools = make(map[string]*pgxpool.Pool)
}

type responseWriter struct {
	http.ResponseWriter
	statusCode int
	written    int64
}

func newResponseWriter(w http.ResponseWriter) *responseWriter {
	return &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	n, err := rw.ResponseWriter.Write(b)
	rw.written += int64(n)
	return n, err
}

func reqLoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := newResponseWriter(w)

		next.ServeHTTP(rw, r)

		logger.Infow("HTTP request completed",
			"url", r.URL.Path,
			"method", r.Method,
			"proto", r.Proto,
			"status", rw.statusCode,
			"duration", time.Since(start).String(),
			"bytes", rw.written,
			"user-agent", r.Header.Get("User-Agent"),
			"remote-addr", r.RemoteAddr,
		)
	})
}

func setupHTTPServer(poolManager *PoolManager) *http.Server {
	mux := http.NewServeMux()

	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/healthz", livenessHandler)
	mux.HandleFunc("/readyz", readinessHandler(poolManager))

	handler := reqLoggingMiddleware(mux)

	return &http.Server{
		Addr:    ":5000",
		Handler: handler,
	}
}

// Liveness - просто возвращает 200, если сервис запущен
func livenessHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK"))
}

// Readiness - проверяет состояние пулов БД
func readinessHandler(poolManager *PoolManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Проверяем, что есть хотя бы один активный пул
		if poolManager == nil {
			http.Error(w, "Pool manager not initialized", http.StatusServiceUnavailable)
			return
		}

		// Проверяем, что все пулы могут пинговаться
		if !poolManager.HealthCheck() {
			http.Error(w, "Database connection unhealthy", http.StatusServiceUnavailable)
			return
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte("Ready"))
	}
}

func (pm *PoolManager) HealthCheck() bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	// Если пулов ещё нет - не готовы
	if len(pm.pools) == 0 {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Проверяем каждый пул
	for dbName, pool := range pm.pools {
		if err := pool.Ping(ctx); err != nil {
			logger.Errorw("Health check failed",
				"database", dbName,
				"error", err,
			)
			return false
		}
	}

	return true
}

func printMetrics() {
	for i, m := range metrics {
		logger.Debug("--- Метрика #%d ---\n", i+1)
		logger.Debug("Name:     %s\n", m.Name)
		logger.Debug("Type:     %s\n", m.Type)
		logger.Debug("SQL:      %s\n", m.SQL)
		logger.Debug("DataBase: %s\n", m.Database)
		logger.Debug("Interval: %d сек.\n", m.Interval)
		logger.Debug("NextRun:  %d (Unix time)\n", m.NextRun)
	}
}

func logPoolStats(pool *pgxpool.Pool, dbName string) {
	stats := pool.Stat()
	logger.Debug("📊 Pool %q: acquired=%d idle=%d total=%d max=%d",
		dbName,
		stats.AcquiredConns(),
		stats.IdleConns(),
		stats.TotalConns(),
		stats.MaxConns(),
	)
}

func runScraper(ctx context.Context, pm *PoolManager, m *Metric, mu *sync.Mutex) {
	logger.Info("🚀 Запущен скрапер метрики %s для БД %s", m.Name, m.Database)

	for {
		// Ждём до NextRun
		mu.Lock()
		nextRun := time.Unix(int64(m.NextRun), 0)
		mu.Unlock()

		sleepDuration := time.Until(nextRun)
		if sleepDuration < 0 {
			sleepDuration = 0
		}

		timer := time.NewTimer(sleepDuration)
		select {
		case <-ctx.Done():
			timer.Stop()
			logger.Info("⏹  Скрапер %q остановлен", m.Name)
			return
		case <-timer.C:
		}

		// Получаем пул для нужной БД
		pool, err := pm.GetPool(m.Database)
		if err != nil {
			logger.Info("❌ Ошибка получения пула для %s: %v", m.Database, err)
			continue
		}

		// Выполняем запрос с таймаутом
		queryCtx, cancel := context.WithTimeout(ctx, time.Duration(cfg.PgReqTimeout)*time.Second)

		start := time.Now()
		var result int64
		logPoolStats(pool, m.Database)
		err = pool.QueryRow(queryCtx, m.SQL).Scan(&result)
		elapsed := time.Since(start)
		logPoolStats(pool, m.Database)
		cancel()

		// Записываем время выполнения
		pgQueryDuration.
			WithLabelValues(m.Name, m.Database).
			Observe(elapsed.Seconds())

		if err != nil {
			logger.Info("❌ Ошибка в метрике %s: %v", m.Name, err)
			// Увеличиваем счётчик ошибок
			pgQueryErrors.WithLabelValues(m.Name, m.Database).Inc()
		} else {
			logger.Info("✅ Метрика %s: значение = %d", m.Name, result)
			// Устанавливаем значение
			pgCounterMetrics.
				WithLabelValues(m.Name, fmt.Sprintf("%ds", m.Interval)).
				Set(float64(result))
		}

		// Сдвигаем NextRun
		mu.Lock()
		m.NextRun = int64(time.Now().Unix()) + m.Interval
		mu.Unlock()

		logger.Info("⏱  Следующий запуск %s в %v",
			m.Name, time.Unix(int64(m.NextRun), 0).Format(time.RFC3339))
	}
}

func main() {
	logger.Info("Starting PG Exporter")
	initConfig()
	parseSqlMetricsConfig()
	// temp
	printMetrics()

	// Создаём контекст с возможностью отмены (для graceful shutdown)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Создаём менеджер пулов
	poolManager := NewPoolManager(cfg)
	defer poolManager.CloseAll()

	// HTTP сервер
	server := setupHTTPServer(poolManager)

	// Запускаем HTTP сервер в горутине
	go func() {
		logger.Info("📊 HTTP сервер запущен на http://localhost:5000")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("Ошибка HTTP сервера: %v", err)
		}
	}()

	// Запускаем горутины
	var wg sync.WaitGroup
	var mu sync.Mutex

	for i := range metrics {
		wg.Add(1)
		go func(m *Metric) {
			defer wg.Done()
			runScraper(ctx, poolManager, m, &mu)
		}(&metrics[i])
	}

	// Ожидание сигнала завершения (Ctrl+C, kill, docker stop)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-stop:
		logger.Info("🛑 Получен сигнал %v, завершаем работу...", sig)
		cancel() // Отменяем контекст — все горутины получат ctx.Done()
	}

	// Graceful shutdown HTTP сервера
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("⚠️ Ошибка при остановке HTTP сервера: %v", err)
	}

	// Ждём, пока все горутины корректно завершатся
	wg.Wait()
	logger.Info("👋 Сервис остановлен")
}
