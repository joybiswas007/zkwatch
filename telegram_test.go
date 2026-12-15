package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/spf13/viper"
)

func newTestMonitor(t *testing.T) (*Monitor, *[]string, <-chan struct{}) {
	t.Helper()

	var (
		mu   sync.Mutex
		sent []string
	)
	done := make(chan struct{}, 10)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err == nil {
			if text := r.FormValue("text"); text != "" {
				mu.Lock()
				sent = append(sent, text)
				mu.Unlock()
				done <- struct{}{}
			}
		} else if err := r.ParseForm(); err == nil {
			if text := r.FormValue("text"); text != "" {
				mu.Lock()
				sent = append(sent, text)
				mu.Unlock()
				done <- struct{}{}
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"result": map[string]any{"message_id": 1},
		})
	}))
	t.Cleanup(srv.Close)

	b, err := bot.New("test-token", bot.WithServerURL(srv.URL), bot.WithSkipGetMe())
	if err != nil {
		t.Fatalf("bot.New: %v", err)
	}

	defaultTZ := 6
	m := &Monitor{
		cfg: Config{
			ZK: ZK{
				ExpectedTimezone: &defaultTZ,
				CheckInterval:    1 * time.Minute,
			},
			Bot: Bot{
				GroupID: 100,
			},
		},
		bot:         b,
		sudoers:     map[int64]struct{}{1: {}},
		checkNow:    make(chan struct{}, 1),
		tzAlerted:   make(map[string]bool),
		downAlerted: make(map[string]bool),
	}
	m.registerHandlers()
	return m, &sent, done
}

func waitForMessage(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Telegram message")
	}
}

func TestHandleDown_ListsOnlyDownTerminals(t *testing.T) {
	m, sent, done := newTestMonitor(t)

	m.UpdateSnapshot([]Terminal{
		{ID: 1, Alias: "Gate A", IPAddress: "10.0.0.1", SN: "SN1", State: "1", TerminalTZ: 6},
		{ID: 2, Alias: "Gate B", IPAddress: "10.0.0.2", SN: "SN2", State: "3", TerminalTZ: 6},
		{ID: 3, Alias: "Gate C", IPAddress: "10.0.0.3", SN: "SN3", State: "3", TerminalTZ: 5},
	})

	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 100, Type: models.ChatTypeGroup},
			From: &models.User{ID: 999},
			Text: "/down",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 5},
			},
		},
	})
	waitForMessage(t, done)

	if len(*sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(*sent))
	}
	msg := (*sent)[0]
	if !strings.Contains(msg, "Down: 2 / Total: 3") {
		t.Errorf("expected summary header in %q", msg)
	}
	if strings.Contains(msg, "Gate A") {
		t.Errorf("did not expect online terminal Gate A in %q", msg)
	}
	if !strings.Contains(msg, "Gate B") || !strings.Contains(msg, "Gate C") {
		t.Errorf("expected down terminals Gate B and Gate C in %q", msg)
	}
}

func TestHandleDown_NoneDown(t *testing.T) {
	m, sent, done := newTestMonitor(t)

	m.UpdateSnapshot([]Terminal{
		{ID: 1, Alias: "Gate A", IPAddress: "10.0.0.1", SN: "SN1", State: "1", TerminalTZ: 6},
	})

	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 100, Type: models.ChatTypeGroup},
			From: &models.User{ID: 999},
			Text: "/down",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 5},
			},
		},
	})
	waitForMessage(t, done)

	if len(*sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(*sent))
	}
	if !strings.Contains((*sent)[0], "No down terminals found.") {
		t.Errorf("expected no down terminals message, got %q", (*sent)[0])
	}
}

func TestHandleDown_NotReady(t *testing.T) {
	m, sent, done := newTestMonitor(t)

	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 100, Type: models.ChatTypeGroup},
			From: &models.User{ID: 999},
			Text: "/down",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 5},
			},
		},
	})
	waitForMessage(t, done)

	if len(*sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(*sent))
	}
	if !strings.Contains((*sent)[0], "No terminal data available yet") && !strings.Contains((*sent)[0], "Token not initialized yet") {
		t.Errorf("unexpected not-ready message: %q", (*sent)[0])
	}
}

func TestConfig_ExpectedTimezoneAndCheckInterval(t *testing.T) {
	t.Cleanup(viper.Reset)

	cfgPath := filepath.Join(t.TempDir(), "zkwatch.yaml")
	content := `
bot:
  group_id: -100123456
  sudoers:
    - 12345
  token: bot-token
zk:
  url: http://127.0.0.1
  port: 8080
  username: admin
  password: secret
  expected_timezone: 0
  check_interval: 30s
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	viper.Reset()
	Init(cfgPath)

	cfg, err := GetAll()
	if err != nil {
		t.Fatalf("GetAll: %v", err)
	}
	if cfg.ZK.ExpectedTZ() != 0 {
		t.Errorf("expected ExpectedTimezone=0, got %d", cfg.ZK.ExpectedTZ())
	}
	if cfg.ZK.CheckInterval != 30*time.Second {
		t.Errorf("expected CheckInterval=30s, got %s", cfg.ZK.CheckInterval)
	}
}

func TestConfig_RequiresTimezoneAndCheckInterval(t *testing.T) {
	t.Cleanup(viper.Reset)

	cfgPath := filepath.Join(t.TempDir(), "zkwatch.yaml")
	content := `
bot:
  group_id: -100123456
  sudoers:
    - 12345
  token: bot-token
zk:
  url: http://127.0.0.1
  port: 8080
  username: admin
  password: secret
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	viper.Reset()
	Init(cfgPath)

	if _, err := GetAll(); err == nil {
		t.Fatal("expected validation error when expected_timezone and check_interval are omitted")
	}
}

func TestCheckTerminalAlerts_ConfiguredTimezone(t *testing.T) {
	m, sent, done := newTestMonitor(t)
	tz := -5
	m.cfg.ZK.ExpectedTimezone = &tz

	m.CheckTerminalAlerts(context.Background(), Terminal{
		Alias:      "NY Gate",
		IPAddress:  "10.0.0.5",
		SN:         "SN-NY",
		State:      "1",
		TerminalTZ: 6,
	})
	waitForMessage(t, done)

	if len(*sent) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(*sent))
	}
	if !strings.Contains((*sent)[0], "Expected: <code>GMT-5</code> | Actual: <code>GMT+6</code>") {
		t.Errorf("unexpected timezone alert message: %q", (*sent)[0])
	}
}

func TestPruneAlertState_RemovesDeletedTerminals(t *testing.T) {
	m, _, done := newTestMonitor(t)

	m.CheckTerminalAlerts(context.Background(), Terminal{
		Alias: "Gate 1", IPAddress: "10.0.0.1", SN: "SN1", State: "3", TerminalTZ: 5,
	})
	waitForMessage(t, done)
	waitForMessage(t, done)

	m.CheckTerminalAlerts(context.Background(), Terminal{
		Alias: "Gate 2", IPAddress: "10.0.0.2", SN: "SN2", State: "3", TerminalTZ: 5,
	})
	waitForMessage(t, done)
	waitForMessage(t, done)

	m.PruneAlertState([]Terminal{
		{SN: "SN1"},
	})

	m.alertMu.Lock()
	defer m.alertMu.Unlock()

	if !m.downAlerted["SN1"] || !m.tzAlerted["SN1"] {
		t.Error("expected SN1 alert state to be retained")
	}
	if m.downAlerted["SN2"] || m.tzAlerted["SN2"] {
		t.Error("expected deleted terminal SN2 to be pruned from alert state")
	}
}
