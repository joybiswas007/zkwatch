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
	if !strings.Contains(msg, "🔴 <b>Gate B</b>") || !strings.Contains(msg, "🔴 <b>Gate C</b>") {
		t.Errorf("expected down terminals Gate B and Gate C with red emoji in %q", msg)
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
		ID:         5,
		Alias:      "NY Gate",
		IPAddress:  "10.0.0.5",
		SN:         "SN-NY",
		State:      "1",
		TerminalTZ: 6,
	})
	waitForMessage(t, done)

	m.CheckTerminalAlerts(context.Background(), Terminal{
		ID:         5,
		Alias:      "NY Gate",
		IPAddress:  "10.0.0.5",
		SN:         "SN-NY",
		State:      "1",
		TerminalTZ: -5,
	})
	waitForMessage(t, done)

	if len(*sent) != 2 {
		t.Fatalf("expected 2 messages (alert + recovery), got %d", len(*sent))
	}
	alert := (*sent)[0]
	if !strings.Contains(alert, "🔴 <b>[WARNING] Timezone Mismatch</b>") ||
		!strings.Contains(alert, "├─ Expected: <code>GMT-5</code> | Actual: <code>GMT+6</code>") ||
		!strings.Contains(alert, "└─ Reboot: <code>/reboot 5</code>") {
		t.Errorf("unexpected timezone alert message: %q", alert)
	}
	recovery := (*sent)[1]
	if !strings.Contains(recovery, "🟢 <b>[RECOVERED] Timezone Restored</b>") ||
		!strings.Contains(recovery, "└─ Timezone: <code>GMT-5</code>") {
		t.Errorf("unexpected timezone recovery message: %q", recovery)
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

func TestRebootTerminals_Success(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotAuth   string
		gotCT     string
		gotReq    RebootRequest
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request body: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(RebootResponse{Detail: "success"})
	}))
	t.Cleanup(srv.Close)

	resp, err := rebootTerminals(context.Background(), srv.URL, "etoken", []int{8})
	if err != nil {
		t.Fatalf("rebootTerminals: %v", err)
	}
	if resp.Detail != "success" {
		t.Errorf("expected detail=success, got %q", resp.Detail)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("expected POST, got %s", gotMethod)
	}
	if gotPath != "/iclock/api/terminals/reboot/" {
		t.Errorf("expected path /iclock/api/terminals/reboot/, got %s", gotPath)
	}
	if gotAuth != "Token etoken" {
		t.Errorf("expected Authorization 'Token etoken', got %q", gotAuth)
	}
	if gotCT != "application/json" {
		t.Errorf("expected Content-Type application/json, got %q", gotCT)
	}
	if len(gotReq.Terminals) != 1 || gotReq.Terminals[0] != 8 {
		t.Errorf("expected terminals [8], got %v", gotReq.Terminals)
	}
}

func TestRebootTerminals_NestedValidationError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"terminals":{"terminals":"Invalid pk \"80\" - object does not exist."}}`))
	}))
	t.Cleanup(srv.Close)

	_, err := rebootTerminals(context.Background(), srv.URL, "etoken", []int{80})
	if err == nil {
		t.Fatal("expected error for invalid pk")
	}
	if !strings.Contains(err.Error(), `Invalid pk "80" - object does not exist.`) {
		t.Errorf("expected nested error message, got %q", err.Error())
	}
}

func TestRebootTerminals_EmptyIDs(t *testing.T) {
	if _, err := rebootTerminals(context.Background(), "http://127.0.0.1", "etoken", nil); err == nil {
		t.Fatal("expected error for empty terminal IDs")
	}
}

func TestHandleStats_ShowsTreeRebootCommand(t *testing.T) {
	m, sent, done := newTestMonitor(t)

	m.UpdateSnapshot([]Terminal{
		{ID: 8, Alias: "Gate A", IPAddress: "10.0.0.1", SN: "SN1", State: "1", TerminalTZ: 6},
		{ID: 9, Alias: "Gate B", IPAddress: "10.0.0.2", SN: "SN2", State: "3", TerminalTZ: 6},
	})

	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 100, Type: models.ChatTypeGroup},
			From: &models.User{ID: 999},
			Text: "/stats",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 6},
			},
		},
	})
	waitForMessage(t, done)

	if len(*sent) != 1 {
		t.Fatalf("expected 1 message, got %d", len(*sent))
	}
	msg := (*sent)[0]
	if !strings.Contains(msg, "🟢 <b>Gate A</b>") || !strings.Contains(msg, "🔴 <b>Gate B</b>") {
		t.Errorf("expected green/red status emojis in /stats output, got %q", msg)
	}
	if !strings.Contains(msg, "├─ ID: <code>8</code>") || !strings.Contains(msg, "└─ Reboot: <code>/reboot 8</code>") {
		t.Errorf("expected tree-style reboot command in /stats output, got %q", msg)
	}
}

func TestHandleReboot_UnauthorizedAndGroupRejected(t *testing.T) {
	m, sent, done := newTestMonitor(t)

	// Non-sudoer in PM
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 999, Type: models.ChatTypePrivate},
			From: &models.User{ID: 999}, // not in sudoers
			Text: "/reboot 8",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	// Sudoer in group chat (PM only)
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 100, Type: models.ChatTypeGroup},
			From: &models.User{ID: 1}, // sudoer
			Text: "/reboot 8",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	if len(*sent) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(*sent))
	}
	if !strings.Contains((*sent)[0], "Unauthorized") {
		t.Errorf("expected unauthorized reply, got %q", (*sent)[0])
	}
	if !strings.Contains((*sent)[1], "private chat") {
		t.Errorf("expected PM-only reply, got %q", (*sent)[1])
	}
}

func TestHandleReboot_SingleIDAndAll(t *testing.T) {
	t.Cleanup(viper.Reset)
	viper.Set("zk.token", "test-api-token")

	var (
		mu      sync.Mutex
		gotReqs []RebootRequest
	)
	zkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req RebootRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		mu.Lock()
		gotReqs = append(gotReqs, req)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(RebootResponse{Detail: "success"})
	}))
	t.Cleanup(zkSrv.Close)

	m, sent, done := newTestMonitor(t)
	parts := strings.Split(strings.TrimPrefix(zkSrv.URL, "http://"), ":")
	m.cfg.ZK.URL = "http://" + parts[0]
	var port int
	if err := json.Unmarshal([]byte(parts[1]), &port); err != nil {
		t.Fatalf("parse port: %v", err)
	}
	m.cfg.ZK.Port = port
	m.UpdateSnapshot([]Terminal{
		{ID: 1, Alias: "Gate A", SN: "SN1"},
		{ID: 2, Alias: "Gate B", SN: "SN2"},
	})

	// /reboot 8
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 1, Type: models.ChatTypePrivate},
			From: &models.User{ID: 1}, // sudoer
			Text: "/reboot 8",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	// /reboot all
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 1, Type: models.ChatTypePrivate},
			From: &models.User{ID: 1}, // sudoer
			Text: "/reboot all",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	if len(gotReqs) != 2 {
		t.Fatalf("expected 2 API requests, got %d", len(gotReqs))
	}
	if len(gotReqs[0].Terminals) != 1 || gotReqs[0].Terminals[0] != 8 {
		t.Errorf("expected first reboot [8], got %v", gotReqs[0].Terminals)
	}
	if len(gotReqs[1].Terminals) != 2 || gotReqs[1].Terminals[0] != 1 || gotReqs[1].Terminals[1] != 2 {
		t.Errorf("expected second reboot [1 2], got %v", gotReqs[1].Terminals)
	}
	if len(*sent) != 2 {
		t.Fatalf("expected 2 Telegram messages, got %d", len(*sent))
	}
	if !strings.Contains((*sent)[0], "terminal ID <code>8</code>") || !strings.Contains((*sent)[0], "success") {
		t.Errorf("unexpected single reboot reply: %q", (*sent)[0])
	}
	if !strings.Contains((*sent)[1], "all 2 terminal(s)") || !strings.Contains((*sent)[1], "success") {
		t.Errorf("unexpected all reboot reply: %q", (*sent)[1])
	}
}

func TestHandleReboot_InvalidUsageAndAPIError(t *testing.T) {
	t.Cleanup(viper.Reset)
	viper.Set("zk.token", "test-api-token")

	zkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"terminals":{"terminals":"Invalid pk \"80\" - object does not exist."}}`))
	}))
	t.Cleanup(zkSrv.Close)

	m, sent, done := newTestMonitor(t)
	parts := strings.Split(strings.TrimPrefix(zkSrv.URL, "http://"), ":")
	m.cfg.ZK.URL = "http://" + parts[0]
	var port int
	if err := json.Unmarshal([]byte(parts[1]), &port); err != nil {
		t.Fatalf("parse port: %v", err)
	}
	m.cfg.ZK.Port = port

	// Missing argument
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 1, Type: models.ChatTypePrivate},
			From: &models.User{ID: 1},
			Text: "/reboot",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	// Invalid ID
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 1, Type: models.ChatTypePrivate},
			From: &models.User{ID: 1},
			Text: "/reboot abc",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	// API error
	m.bot.ProcessUpdate(context.Background(), &models.Update{
		Message: &models.Message{
			Chat: models.Chat{ID: 1, Type: models.ChatTypePrivate},
			From: &models.User{ID: 1},
			Text: "/reboot 80",
			Entities: []models.MessageEntity{
				{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: 7},
			},
		},
	})
	waitForMessage(t, done)

	if len(*sent) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(*sent))
	}
	if !strings.Contains((*sent)[0], "Usage:") {
		t.Errorf("expected usage message, got %q", (*sent)[0])
	}
	if !strings.Contains((*sent)[1], "Invalid terminal ID") {
		t.Errorf("expected invalid ID message, got %q", (*sent)[1])
	}
	if !strings.Contains((*sent)[2], "Invalid pk &#34;80&#34; - object does not exist.") {
		t.Errorf("expected escaped API error message, got %q", (*sent)[2])
	}
}

func TestRequireAuthorized_DeletesCommandMessage(t *testing.T) {
	var (
		mu      sync.Mutex
		deleted []string
		sent    []string
	)
	done := make(chan struct{}, 10)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		switch {
		case strings.HasSuffix(r.URL.Path, "/deleteMessage"):
			mu.Lock()
			deleted = append(deleted, r.FormValue("chat_id")+":"+r.FormValue("message_id"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
			return
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			mu.Lock()
			sent = append(sent, r.FormValue("text"))
			mu.Unlock()
			done <- struct{}{}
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
			ZK:  ZK{ExpectedTimezone: &defaultTZ, CheckInterval: time.Minute},
			Bot: Bot{GroupID: 100},
		},
		bot:         b,
		sudoers:     map[int64]struct{}{1: {}},
		checkNow:    make(chan struct{}, 1),
		tzAlerted:   make(map[string]bool),
		downAlerted: make(map[string]bool),
	}
	m.registerHandlers()
	m.UpdateSnapshot([]Terminal{
		{ID: 1, Alias: "Gate A", State: "1", TerminalTZ: 6},
	})

	cmds := []struct {
		id   int
		text string
	}{
		{id: 11, text: "/help"},
		{id: 12, text: "/stats"},
		{id: 13, text: "/down"},
	}

	for _, c := range cmds {
		m.bot.ProcessUpdate(context.Background(), &models.Update{
			Message: &models.Message{
				ID:   c.id,
				Chat: models.Chat{ID: 100, Type: models.ChatTypeGroup},
				From: &models.User{ID: 999},
				Text: c.text,
				Entities: []models.MessageEntity{
					{Type: models.MessageEntityTypeBotCommand, Offset: 0, Length: len(c.text)},
				},
			},
		})
		waitForMessage(t, done)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 3 || deleted[0] != "100:11" || deleted[1] != "100:12" || deleted[2] != "100:13" {
		t.Fatalf("expected deleted [100:11 100:12 100:13], got %v", deleted)
	}
	if len(sent) != 3 {
		t.Fatalf("expected 3 replies, got %d", len(sent))
	}
}
