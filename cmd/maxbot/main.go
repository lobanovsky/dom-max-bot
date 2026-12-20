package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	maxbot "github.com/max-messenger/max-bot-api-client-go/v2"
	"github.com/max-messenger/max-bot-api-client-go/v2/model"
)

type config struct {
	maxToken      string
	webhookURL    string
	webhookSecret string
	internalToken string
	bindingCode   string
	domURL        string
	statePath     string
	listenAddress string
}

type notification struct {
	ID   int64           `json:"id"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type notificationData struct {
	AnnouncementID int64    `json:"announcement_id"`
	Title          string   `json:"title"`
	RequestID      int64    `json:"request_id"`
	ResidentName   string   `json:"resident_name"`
	RecipientName  string   `json:"recipient_name"`
	Premises       []string `json:"premises"`
	Description    string   `json:"description"`
	Urgent         bool     `json:"urgent"`
	Zone           string   `json:"zone"`
	Vehicles       []string `json:"vehicles"`
}

type savedState struct {
	RecipientUserID int64   `json:"recipient_user_id"`
	ProcessedIDs    []int64 `json:"processed_ids"`
}

type stateStore struct {
	mu   sync.Mutex
	path string
	data savedState
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := loadConfig()
	if err != nil {
		log.Error("неверная конфигурация", "err", err)
		os.Exit(1)
	}
	state, err := loadState(cfg.statePath)
	if err != nil {
		log.Error("не удалось прочитать состояние", "err", err)
		os.Exit(1)
	}
	var api *maxbot.Api
	if cfg.maxToken != "" {
		api, err = maxbot.NewApi(cfg.maxToken)
		if err != nil {
			log.Error("не удалось настроить MAX API", "err", err)
			os.Exit(1)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if api != nil && cfg.webhookURL != "" && cfg.webhookSecret != "" {
		go subscribeWithRetry(ctx, api, cfg, log)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	if api != nil {
		mux.Handle("POST /webhook", api.GetHandler(func(ctx context.Context, update model.Update) {
			handleUpdate(ctx, api, state, cfg.bindingCode, update, log)
		}, cfg.webhookSecret))
	}
	mux.HandleFunc("POST /internal/notifications", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r, cfg.internalToken) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if api == nil {
			http.Error(w, "MAX bot is not configured", http.StatusServiceUnavailable)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
		var item notification
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&item); err != nil || item.ID <= 0 {
			http.Error(w, "invalid notification", http.StatusBadRequest)
			return
		}
		var data notificationData
		if err := json.Unmarshal(item.Data, &data); err != nil {
			http.Error(w, "invalid notification data", http.StatusBadRequest)
			return
		}
		if err := state.deliver(item.ID, func(userID int64) error {
			message := formatNotification(cfg.domURL, item.Type, data)
			work, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			_, err := api.Messages.Send(work, maxbot.NewMessage().SetUser(userID).SetText(message).SetFormat(model.FormatHTML).SetDisableLinkPreview(true))
			return err
		}); err != nil {
			log.Warn("не удалось отправить уведомление MAX", "event_id", item.ID, "err", err)
			http.Error(w, "notification delivery failed", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	server := &http.Server{Addr: cfg.listenAddress, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	log.Info("MAX-бот запущен", "addr", cfg.listenAddress)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("ошибка HTTP-сервера", "err", err)
		os.Exit(1)
	}
}

func loadConfig() (config, error) {
	cfg := config{
		maxToken:      strings.TrimSpace(os.Getenv("MAX_BOT_TOKEN")),
		webhookURL:    strings.TrimSpace(os.Getenv("MAX_WEBHOOK_URL")),
		webhookSecret: strings.TrimSpace(os.Getenv("MAX_WEBHOOK_SECRET")),
		internalToken: strings.TrimSpace(os.Getenv("BOT_INTERNAL_TOKEN")),
		bindingCode:   strings.TrimSpace(os.Getenv("BOT_BINDING_CODE")),
		domURL:        strings.TrimRight(strings.TrimSpace(os.Getenv("DOM_ADMIN_URL")), "/"),
		statePath:     strings.TrimSpace(os.Getenv("BOT_STATE_FILE")),
		listenAddress: strings.TrimSpace(os.Getenv("HTTP_ADDR")),
	}
	if cfg.internalToken == "" {
		return cfg, errors.New("BOT_INTERNAL_TOKEN обязателен")
	}
	if cfg.maxToken != "" && (cfg.bindingCode == "" || cfg.webhookSecret == "" || cfg.webhookURL == "") {
		return cfg, errors.New("для MAX задайте MAX_WEBHOOK_URL, MAX_WEBHOOK_SECRET и BOT_BINDING_CODE")
	}
	if cfg.domURL == "" {
		cfg.domURL = "https://dom.lobanovsky.ru"
	}
	if cfg.statePath == "" {
		cfg.statePath = "/data/state.json"
	}
	if cfg.listenAddress == "" {
		cfg.listenAddress = ":8080"
	}
	return cfg, nil
}

func loadState(path string) (*stateStore, error) {
	state := &stateStore{path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, &state.data); err != nil {
		return nil, err
	}
	return state, nil
}

func (s *stateStore) bind(userID int64, message, code string) bool {
	if userID <= 0 || code == "" || subtle.ConstantTimeCompare([]byte(message), []byte(code)) != 1 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.RecipientUserID != 0 {
		return false
	}
	s.data.RecipientUserID = userID
	if err := s.saveLocked(); err != nil {
		s.data.RecipientUserID = 0
		return false
	}
	return true
}

func (s *stateStore) recipient() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.RecipientUserID
}

func (s *stateStore) deliver(id int64, send func(int64) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, done := range s.data.ProcessedIDs {
		if done == id {
			return nil
		}
	}
	if s.data.RecipientUserID == 0 {
		return errors.New("получатель ещё не привязан")
	}
	if err := send(s.data.RecipientUserID); err != nil {
		return err
	}
	s.data.ProcessedIDs = append(s.data.ProcessedIDs, id)
	if len(s.data.ProcessedIDs) > 2000 {
		s.data.ProcessedIDs = append([]int64(nil), s.data.ProcessedIDs[len(s.data.ProcessedIDs)-2000:]...)
	}
	return s.saveLocked()
}

func (s *stateStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}

func authorized(r *http.Request, token string) bool {
	if token == "" {
		return false
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return len(got) == len(token) && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

func handleUpdate(ctx context.Context, api *maxbot.Api, state *stateStore, code string, update model.Update, log *slog.Logger) {
	if update.IsChannel {
		return
	}
	userID := update.UserID
	if userID == 0 {
		userID = update.GetUser().UserID
	}
	switch update.UpdateType {
	case model.UpdateBotStarted:
		if state.recipient() == userID && userID > 0 {
			return
		}
		if state.recipient() == 0 && userID > 0 {
			sendText(ctx, api, userID, "Чтобы подключить уведомления ТСН, отправьте боту одноразовый код привязки.", log)
		}
	case model.UpdateMessageCreated:
		if userID <= 0 || update.GetMessage().Sender.IsBot {
			return
		}
		if state.bind(userID, strings.TrimSpace(update.GetMessage().Body.Text), code) {
			sendText(ctx, api, userID, "Уведомления о новых заявках подключены.", log)
			log.Info("получатель уведомлений MAX привязан")
		}
	}
}

func sendText(ctx context.Context, api *maxbot.Api, userID int64, text string, log *slog.Logger) {
	work, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := api.Messages.Send(work, maxbot.NewMessage().SetUser(userID).SetText(text)); err != nil {
		log.Warn("не удалось ответить в MAX", "err", err)
	}
}

func subscribeWithRetry(ctx context.Context, api *maxbot.Api, cfg config, log *slog.Logger) {
	for {
		work, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err := api.Subscriptions.Subscribe(work, cfg.webhookURL, cfg.webhookSecret,
			[]string{"bot_started", "message_created"}, "")
		cancel()
		if err == nil {
			log.Info("webhook MAX зарегистрирован", "url", cfg.webhookURL)
			return
		}
		log.Warn("не удалось зарегистрировать webhook MAX; повтор через минуту", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func formatNotification(baseURL, eventType string, data notificationData) string {
	requestPath := "/resident-requests"
	title := "Новая заявка от жителя"
	if eventType == "gate_request" {
		requestPath = "/gate-access"
		title = "Новая заявка на доступ"
	}
	if data.Urgent {
		title = "СРОЧНО · " + title
	}
	lines := []string{title, "Заявка № " + itoa(data.RequestID)}
	if eventType == "resident_announcement" {
		requestPath = "/resident-announcements"
		lines = []string{"Новое объявление № " + itoa(data.AnnouncementID), notificationField("Заголовок", compact(data.Title, 100))}
	}
	if data.ResidentName != "" {
		lines = append(lines, notificationField("Житель", compact(data.ResidentName, 100)))
	}
	if data.RecipientName != "" {
		lines = append(lines, notificationField("Для", compact(data.RecipientName, 100)))
	}
	if len(data.Premises) > 0 {
		lines = append(lines, notificationField("Объект", compact(strings.Join(data.Premises, ", "), 240)))
	}
	if data.Zone != "" {
		zone := data.Zone
		switch data.Zone {
		case "courtyard":
			zone = "Двор"
		case "parking":
			zone = "Паркинг"
		}
		lines = append(lines, notificationField("Зона", zone))
	}
	if len(data.Vehicles) > 0 {
		lines = append(lines, notificationField("Автомобили", compact(strings.Join(data.Vehicles, ", "), 240)))
	}
	if data.Description != "" {
		lines = append(lines, notificationField("Описание", compact(data.Description, 360)))
	}
	adminURL := html.EscapeString(strings.TrimRight(baseURL, "/") + requestPath)
	lines = append(lines, `<a href="`+adminURL+`">Открыть в админке</a>`)
	return strings.Join(lines, "\n")
}

func notificationField(label, value string) string {
	return "<b>" + html.EscapeString(label) + ":</b> " + html.EscapeString(value)
}

func compact(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return value
}

func itoa(value int64) string {
	return strconv.FormatInt(value, 10)
}
