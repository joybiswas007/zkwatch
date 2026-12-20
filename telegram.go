package main

import (
	"context"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

const maxTelegramMessageLen = 4000

// Monitor coordinates terminal polling, alert deduplication, and Telegram bot commands.
type Monitor struct {
	cfg     Config
	bot     *bot.Bot
	sudoers map[int64]struct{}

	mu          sync.RWMutex
	terminals   []Terminal
	lastChecked time.Time

	checkNow    chan struct{}
	alertMu     sync.Mutex
	tzAlerted   map[string]bool
	downAlerted map[string]bool
}

// NewMonitor initializes the Telegram bot and registers command handlers.
func NewMonitor(cfg Config) (*Monitor, error) {
	sudoers := make(map[int64]struct{}, len(cfg.Bot.Sudoers))
	for _, id := range cfg.Bot.Sudoers {
		sudoers[id] = struct{}{}
	}

	m := &Monitor{
		cfg:         cfg,
		sudoers:     sudoers,
		checkNow:    make(chan struct{}, 1),
		tzAlerted:   make(map[string]bool),
		downAlerted: make(map[string]bool),
	}

	b, err := bot.New(cfg.Bot.Token)
	if err != nil {
		return nil, fmt.Errorf("create telegram bot: %w", err)
	}

	m.bot = b
	m.registerHandlers()
	return m, nil
}

func (m *Monitor) registerHandlers() {
	m.bot.RegisterHandler(
		bot.HandlerTypeMessageText,
		"help",
		bot.MatchTypeCommandStartOnly,
		m.handleHelp,
		m.requireAuthorized,
	)

	m.bot.RegisterHandler(
		bot.HandlerTypeMessageText,
		"stats",
		bot.MatchTypeCommandStartOnly,
		m.handleStats,
		m.requireAuthorized,
	)

	m.bot.RegisterHandler(
		bot.HandlerTypeMessageText,
		"down",
		bot.MatchTypeCommandStartOnly,
		m.handleDown,
		m.requireAuthorized,
	)

	m.bot.RegisterHandler(
		bot.HandlerTypeMessageText,
		"reboot",
		bot.MatchTypeCommandStartOnly,
		m.handleReboot,
		m.requireSudoerPM,
	)

	for _, cmd := range []string{"token", "refresh"} {
		m.bot.RegisterHandler(
			bot.HandlerTypeMessageText,
			cmd,
			bot.MatchTypeCommandStartOnly,
			m.handleRefreshToken,
			m.requireSudoerPM,
		)
	}
}

// RequestCheck schedules an immediate terminal check if one is not already queued.
func (m *Monitor) RequestCheck() {
	select {
	case m.checkNow <- struct{}{}:
	default:
	}
}

// CheckNow returns a channel notified when an immediate check is requested.
func (m *Monitor) CheckNow() <-chan struct{} {
	return m.checkNow
}

// StartBot starts Telegram long-polling until ctx is canceled.
func (m *Monitor) StartBot(ctx context.Context) {
	log.Println("Telegram bot started")
	m.bot.Start(ctx)
	log.Println("Telegram bot stopped")
}

// UpdateSnapshot saves the latest terminal list for /stats queries.
func (m *Monitor) UpdateSnapshot(terminals []Terminal) {
	copied := make([]Terminal, len(terminals))
	copy(copied, terminals)

	m.mu.Lock()
	m.terminals = copied
	m.lastChecked = time.Now()
	m.mu.Unlock()
}

// PruneAlertState removes alert entries for terminals no longer present in the latest snapshot.
func (m *Monitor) PruneAlertState(terminals []Terminal) {
	active := make(map[string]struct{}, len(terminals))
	for _, t := range terminals {
		active[t.SN] = struct{}{}
	}

	m.alertMu.Lock()
	defer m.alertMu.Unlock()

	for sn := range m.tzAlerted {
		if _, ok := active[sn]; !ok {
			delete(m.tzAlerted, sn)
		}
	}
	for sn := range m.downAlerted {
		if _, ok := active[sn]; !ok {
			delete(m.downAlerted, sn)
		}
	}
}

// CheckTerminalAlerts evaluates timezone and availability states and sends deduplicated group alerts.
func (m *Monitor) CheckTerminalAlerts(ctx context.Context, t Terminal) {
	m.alertMu.Lock()
	defer m.alertMu.Unlock()
	expectedTZ := m.cfg.ZK.ExpectedTZ()
	m.syncAlertState(
		ctx,
		m.tzAlerted,
		t.SN,
		t.TerminalTZ != expectedTZ,
		func() string {
			return fmt.Sprintf(
				"🔴 <b>[WARNING] Timezone Mismatch</b>\n  ├─ Alias: <code>%s</code>\n  ├─ ID: <code>%d</code> | IP: <code>%s</code> | SN: <code>%s</code>\n  ├─ Expected: <code>%s</code> | Actual: <code>%s</code>\n  └─ Reboot: <code>/reboot %d</code>",
				html.EscapeString(t.Alias),
				t.ID,
				html.EscapeString(t.IPAddress),
				html.EscapeString(t.SN),
				formatGMTOffset(expectedTZ),
				formatGMTOffset(t.TerminalTZ),
				t.ID,
			)
		},
		func() string {
			return fmt.Sprintf(
				"🟢 <b>[RECOVERED] Timezone Restored</b>\n  ├─ Alias: <code>%s</code>\n  ├─ ID: <code>%d</code> | IP: <code>%s</code> | SN: <code>%s</code>\n  └─ Timezone: <code>%s</code>",
				html.EscapeString(t.Alias),
				t.ID,
				html.EscapeString(t.IPAddress),
				html.EscapeString(t.SN),
				formatGMTOffset(t.TerminalTZ),
			)
		},
	)

	m.syncAlertState(
		ctx,
		m.downAlerted,
		t.SN,
		t.IsDown(),
		func() string {
			return fmt.Sprintf(
				"🔴 <b>[WARNING] Terminal Down</b>\n  ├─ Alias: <code>%s</code>\n  ├─ ID: <code>%d</code> | IP: <code>%s</code> | SN: <code>%s</code>\n  ├─ Status: <code>%s</code>\n  └─ Reboot: <code>/reboot %d</code>",
				html.EscapeString(t.Alias),
				t.ID,
				html.EscapeString(t.IPAddress),
				html.EscapeString(t.SN),
				html.EscapeString(t.StatusLabel()),
				t.ID,
			)
		},
		func() string {
			return fmt.Sprintf(
				"🟢 <b>[RECOVERED] Terminal Online</b>\n  ├─ Alias: <code>%s</code>\n  ├─ ID: <code>%d</code> | IP: <code>%s</code> | SN: <code>%s</code>\n  └─ Status: <code>%s</code>",
				html.EscapeString(t.Alias),
				t.ID,
				html.EscapeString(t.IPAddress),
				html.EscapeString(t.SN),
				html.EscapeString(t.StatusLabel()),
			)
		},
	)
}

func (m *Monitor) syncAlertState(
	ctx context.Context,
	state map[string]bool,
	key string,
	hasIssue bool,
	alertText func() string,
	recoverText func() string,
) {
	if hasIssue {
		if !state[key] {
			if err := m.sendHTML(ctx, m.cfg.Bot.GroupID, alertText()); err != nil {
				log.Printf("Failed to send Telegram alert for %s: %v", key, err)
				return
			}
			state[key] = true
		}
		return
	}

	if state[key] {
		if err := m.sendHTML(ctx, m.cfg.Bot.GroupID, recoverText()); err != nil {
			log.Printf("Failed to send Telegram recovery for %s: %v", key, err)
			return
		}
		delete(state, key)
	}
}

func (m *Monitor) requireAuthorized(next bot.HandlerFunc) bot.HandlerFunc {
	return func(ctx context.Context, b *bot.Bot, update *models.Update) {
		if update.Message == nil {
			return
		}

		chatID := update.Message.Chat.ID
		if chatID == m.cfg.Bot.GroupID {
			m.deleteMessage(ctx, chatID, update.Message.ID)
			next(ctx, b, update)
			return
		}

		if update.Message.From == nil || !m.isSudoer(update.Message.From.ID) {
			if update.Message.From != nil {
				log.Printf("Unauthorized command attempt by user ID %d in chat %d", update.Message.From.ID, chatID)
			}
			if err := m.sendHTML(ctx, chatID, "Unauthorized."); err != nil {
				log.Printf("Failed to send unauthorized reply: %v", err)
			}
			return
		}

		m.deleteMessage(ctx, chatID, update.Message.ID)
		next(ctx, b, update)
	}
}

func (m *Monitor) requireSudoerPM(next bot.HandlerFunc) bot.HandlerFunc {
	return func(ctx context.Context, b *bot.Bot, update *models.Update) {
		if update.Message == nil || update.Message.From == nil {
			return
		}

		chatID := update.Message.Chat.ID
		if update.Message.Chat.Type != models.ChatTypePrivate {
			if err := m.sendHTML(ctx, chatID, "This command can only be used in private chat."); err != nil {
				log.Printf("Failed to send PM-only reply: %v", err)
			}
			return
		}

		userID := update.Message.From.ID
		if !m.isSudoer(userID) {
			log.Printf("Unauthorized PM command attempt by user ID %d", userID)
			if err := m.sendHTML(ctx, chatID, "Unauthorized."); err != nil {
				log.Printf("Failed to send unauthorized reply: %v", err)
			}
			return
		}

		next(ctx, b, update)
	}
}

func (m *Monitor) isSudoer(userID int64) bool {
	_, ok := m.sudoers[userID]
	return ok
}

func (m *Monitor) handleRefreshToken(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil {
		return
	}

	chatID := update.Message.Chat.ID
	token, err := getToken(ctx, m.cfg.ZK.BaseURL(), m.cfg.ZK.Username, m.cfg.ZK.Password)
	if err != nil {
		log.Printf("Failed to refresh ZK token: %v", err)
		if sendErr := m.sendHTML(ctx, chatID, fmt.Sprintf("Failed to fetch token: <code>%s</code>", html.EscapeString(err.Error()))); sendErr != nil {
			log.Printf("Failed to send token error reply: %v", sendErr)
		}
		return
	}

	if err := SaveZKToken(token); err != nil {
		log.Printf("Failed to save ZK token to config: %v", err)
		if sendErr := m.sendHTML(ctx, chatID, fmt.Sprintf("Token fetched, but failed to save to config: <code>%s</code>", html.EscapeString(err.Error()))); sendErr != nil {
			log.Printf("Failed to send token save error reply: %v", sendErr)
		}
		return
	}

	m.RequestCheck()
	log.Printf("ZK token saved by sudoer %d", update.Message.From.ID)

	if err := m.sendHTML(ctx, chatID, "Token saved. Running terminal check now."); err != nil {
		log.Printf("Failed to send token success reply: %v", err)
	}
}

func (m *Monitor) handleHelp(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil {
		return
	}

	text := fmt.Sprintf(
		"<b>ZKTeco TZ Monitor</b>\n\n"+
			"<b>Commands:</b>\n"+
			"/stats - Show terminal ID, IP, serial number, status, and timezone\n"+
			"/down - List all down terminals\n"+
			"/reboot &lt;id|all&gt; - Reboot a terminal by ID or all terminals (sudoers in PM only)\n"+
			"/token - Fetch or refresh the ZKTeco API token (sudoers in PM only)\n"+
			"/refresh - Alias for /token (sudoers in PM only)\n"+
			"/help - Show this help message\n\n"+
			"<i>Checking every %s (Expected TZ: %s)</i>",
		m.cfg.ZK.CheckInterval,
		formatGMTOffset(m.cfg.ZK.ExpectedTZ()),
	)

	if err := m.sendHTML(ctx, update.Message.Chat.ID, text); err != nil {
		log.Printf("Failed to send /help reply: %v", err)
	}
}

func (m *Monitor) handleStats(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil {
		return
	}

	terminals, lastChecked, ok := m.ensureSnapshotReady(ctx, update.Message.Chat.ID, "/stats")
	if !ok {
		return
	}

	var onlineCount, downCount, tzIssues int
	entries := make([]string, 0, len(terminals))
	for _, t := range terminals {
		switch t.State {
		case "1":
			onlineCount++
		case "3":
			downCount++
		}
		if t.TerminalTZ != m.cfg.ZK.ExpectedTZ() {
			tzIssues++
		}

		entries = append(entries, formatStatsEntry(t))
	}

	header := fmt.Sprintf(
		"<b>Terminal Stats</b> (Total: %d | Online: %d | Down: %d | TZ Issues: %d)\n<i>Updated: %s</i>\n\n",
		len(terminals),
		onlineCount,
		downCount,
		tzIssues,
		lastChecked.Format("2006-01-02 15:04:05"),
	)

	if len(entries) == 0 {
		if err := m.sendHTML(ctx, update.Message.Chat.ID, header+"No terminals found."); err != nil {
			log.Printf("Failed to send /stats reply: %v", err)
		}
		return
	}

	m.sendChunkedHTML(ctx, update.Message.Chat.ID, header, entries)
}

func (m *Monitor) handleDown(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil {
		return
	}

	terminals, lastChecked, ok := m.ensureSnapshotReady(ctx, update.Message.Chat.ID, "/down")
	if !ok {
		return
	}

	var entries []string
	for _, t := range terminals {
		if t.IsDown() {
			entries = append(entries, formatStatsEntry(t))
		}
	}

	header := fmt.Sprintf(
		"<b>Down Terminals</b> (Down: %d / Total: %d)\n<i>Updated: %s</i>\n\n",
		len(entries),
		len(terminals),
		lastChecked.Format("2006-01-02 15:04:05"),
	)

	if len(entries) == 0 {
		if err := m.sendHTML(ctx, update.Message.Chat.ID, header+"No down terminals found."); err != nil {
			log.Printf("Failed to send /down reply: %v", err)
		}
		return
	}

	m.sendChunkedHTML(ctx, update.Message.Chat.ID, header, entries)
}

func (m *Monitor) handleReboot(ctx context.Context, b *bot.Bot, update *models.Update) {
	if update.Message == nil || update.Message.From == nil {
		return
	}

	chatID := update.Message.Chat.ID
	fields := strings.Fields(update.Message.Text)
	if len(fields) != 2 {
		if err := m.sendHTML(ctx, chatID, "Usage: <code>/reboot &lt;id|all&gt;</code>\nExamples:\n• <code>/reboot 8</code>\n• <code>/reboot all</code>"); err != nil {
			log.Printf("Failed to send /reboot usage reply: %v", err)
		}
		return
	}

	token := GetZKToken()
	if token == "" {
		if err := m.sendHTML(ctx, chatID, "Token not initialized yet. A sudoer must run /token or /refresh in private chat."); err != nil {
			log.Printf("Failed to send /reboot token-missing reply: %v", err)
		}
		return
	}

	arg := strings.ToLower(fields[1])
	var (
		targetIDs   []int
		targetLabel string
	)

	if arg == "all" {
		terminals, _, ok := m.ensureSnapshotReady(ctx, chatID, "/reboot")
		if !ok {
			return
		}
		if len(terminals) == 0 {
			if err := m.sendHTML(ctx, chatID, "No terminals found to reboot."); err != nil {
				log.Printf("Failed to send /reboot empty reply: %v", err)
			}
			return
		}
		targetIDs = make([]int, 0, len(terminals))
		for _, t := range terminals {
			targetIDs = append(targetIDs, t.ID)
		}
		targetLabel = fmt.Sprintf("all %d terminal(s)", len(targetIDs))
	} else {
		id, err := strconv.Atoi(arg)
		if err != nil || id <= 0 {
			if sendErr := m.sendHTML(ctx, chatID, "Invalid terminal ID. Usage: <code>/reboot &lt;id|all&gt;</code>"); sendErr != nil {
				log.Printf("Failed to send /reboot invalid-id reply: %v", sendErr)
			}
			return
		}
		targetIDs = []int{id}
		targetLabel = fmt.Sprintf("terminal ID <code>%d</code>", id)
	}

	result, err := rebootTerminals(ctx, m.cfg.ZK.BaseURL(), token, targetIDs)
	if err != nil {
		log.Printf("Failed to reboot %v (requested by sudoer %d): %v", targetIDs, update.Message.From.ID, err)
		if sendErr := m.sendHTML(ctx, chatID, fmt.Sprintf("Failed to reboot %s: <code>%s</code>", targetLabel, html.EscapeString(err.Error()))); sendErr != nil {
			log.Printf("Failed to send /reboot error reply: %v", sendErr)
		}
		return
	}

	detail := result.Detail
	if detail == "" {
		detail = "success"
	}

	log.Printf("Reboot requested for %v by sudoer %d: %s", targetIDs, update.Message.From.ID, detail)
	if err := m.sendHTML(ctx, chatID, fmt.Sprintf("Reboot command sent for %s: <code>%s</code>", targetLabel, html.EscapeString(detail))); err != nil {
		log.Printf("Failed to send /reboot success reply: %v", err)
	}
}

func (m *Monitor) ensureSnapshotReady(ctx context.Context, chatID int64, cmd string) ([]Terminal, time.Time, bool) {
	m.mu.RLock()
	terminals := make([]Terminal, len(m.terminals))
	copy(terminals, m.terminals)
	lastChecked := m.lastChecked
	m.mu.RUnlock()

	if lastChecked.IsZero() {
		msg := "No terminal data available yet. Please try again in a moment."
		if GetZKToken() == "" {
			msg = "Token not initialized yet. A sudoer must run /token or /refresh in private chat."
		}
		if err := m.sendHTML(ctx, chatID, msg); err != nil {
			log.Printf("Failed to send %s reply: %v", cmd, err)
		}
		return nil, time.Time{}, false
	}

	return terminals, lastChecked, true
}

func formatStatsEntry(t Terminal) string {
	return fmt.Sprintf(
		"%s <b>%s</b>\n  ├─ ID: <code>%d</code> | IP: <code>%s</code> | SN: <code>%s</code>\n  ├─ Status: <code>%s</code> | TZ: <code>%s</code>\n  └─ Reboot: <code>/reboot %d</code>",
		t.StatusEmoji(),
		html.EscapeString(t.Alias),
		t.ID,
		html.EscapeString(t.IPAddress),
		html.EscapeString(t.SN),
		html.EscapeString(t.StatusLabel()),
		formatGMTOffset(t.TerminalTZ),
		t.ID,
	)
}

func (m *Monitor) sendChunkedHTML(ctx context.Context, chatID int64, header string, entries []string) {
	var sb strings.Builder
	sb.WriteString(header)

	for _, entry := range entries {
		addition := entry + "\n"
		if sb.Len()+len(addition) > maxTelegramMessageLen {
			if err := m.sendHTML(ctx, chatID, sb.String()); err != nil {
				log.Printf("Failed to send chunk: %v", err)
				return
			}
			sb.Reset()
		}
		sb.WriteString(addition)
	}

	if sb.Len() > 0 {
		if err := m.sendHTML(ctx, chatID, sb.String()); err != nil {
			log.Printf("Failed to send chunk: %v", err)
		}
	}
}

func (m *Monitor) sendHTML(ctx context.Context, chatID int64, text string) error {
	_, err := m.bot.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:    chatID,
		Text:      text,
		ParseMode: models.ParseModeHTML,
	})
	return err
}

func (m *Monitor) deleteMessage(ctx context.Context, chatID int64, messageID int) {
	if messageID == 0 {
		return
	}
	if _, err := m.bot.DeleteMessage(ctx, &bot.DeleteMessageParams{
		ChatID:    chatID,
		MessageID: messageID,
	}); err != nil {
		log.Printf("Failed to delete command message %d in chat %d: %v", messageID, chatID, err)
	}
}
