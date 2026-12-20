package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	Limit           int = 20
	ShutdownTimeout     = 10 * time.Second
)

var httpClient = &http.Client{
	Timeout: 30 * time.Second,
}

func main() {
	var cfgFile string

	flag.StringVar(&cfgFile, "conf", "", "Path to configuration file (default: $PWD/.zkwatch.yaml)")
	flag.Parse()

	Init(cfgFile)

	cfg, err := GetAll()
	if err != nil {
		log.Panic(err)
	}
	monitor, err := NewMonitor(cfg)
	if err != nil {
		log.Panic(err)
	}

	ctx, stop := signal.NotifyContext(
		context.Background(),
		syscall.SIGINT,
		syscall.SIGTERM,
	)
	defer stop()

	workerDone := make(chan struct{})
	var wg sync.WaitGroup

	wg.Go(func() {
		monitor.StartBot(ctx)
	})

	wg.Go(func() {
		ticker := time.NewTicker(cfg.ZK.CheckInterval)
		defer ticker.Stop()

		// Run immediately on startup
		checkAllTerminals(ctx, monitor)

		for {
			select {
			case <-ctx.Done():
				return
			case <-monitor.CheckNow():
				checkAllTerminals(ctx, monitor)
				ticker.Reset(cfg.ZK.CheckInterval)
			case <-ticker.C:
				checkAllTerminals(ctx, monitor)
			}
		}
	})

	go func() {
		wg.Wait()
		close(workerDone)
	}()

	gracefulShutdown(ctx, stop, workerDone)

}

func checkAllTerminals(ctx context.Context, monitor *Monitor) {
	token := GetZKToken()
	if token == "" {
		log.Println("ZK token not set; waiting for sudoer to run /token or /refresh in PM")
		return
	}

	log.Println("Starting terminal check...")

	page := 1
	totalChecked := 0
	totalIssues := 0
	var allTerminals []Terminal

	for {
		// Check for shutdown
		if ctx.Err() != nil {
			log.Println("Terminal check cancelled")
			return
		}

		terminals, err := getTerminals(ctx, monitor.cfg.ZK.BaseURL(), token, page, Limit)
		if err != nil {
			log.Printf("Failed to fetch terminals on page %d: %v", page, err)
			return
		}

		// Check again after API response
		if ctx.Err() != nil {
			log.Println("Terminal check cancelled")
			return
		}

		for _, terminal := range terminals.Data {
			if ctx.Err() != nil {
				log.Println("Terminal check cancelled")
				return
			}

			totalChecked++
			allTerminals = append(allTerminals, terminal)

			if terminal.IsDown() {
				totalIssues++
				log.Printf(
					"[WARNING] Terminal down | IP: %s | Alias: %s | SN: %s | Status: %s",
					terminal.IPAddress,
					terminal.Alias,
					terminal.SN,
					terminal.StatusLabel(),
				)
			}

			expectedTZ := monitor.cfg.ZK.ExpectedTZ()
			if terminal.TerminalTZ != expectedTZ {
				totalIssues++
				log.Printf(
					"[WARNING] Timezone mismatch | IP: %s | Alias: %s | SN: %s | Expected: %s | Actual: %s",
					terminal.IPAddress,
					terminal.Alias,
					terminal.SN,
					formatGMTOffset(expectedTZ),
					formatGMTOffset(terminal.TerminalTZ),
				)
			}

			if !terminal.IsDown() && terminal.TerminalTZ == expectedTZ {
				log.Printf(
					"[OK] IP: %s | Alias: %s | SN: %s | Status: %s | Timezone: %s",
					terminal.IPAddress,
					terminal.Alias,
					terminal.SN,
					terminal.StatusLabel(),
					formatGMTOffset(terminal.TerminalTZ),
				)
			}

			monitor.CheckTerminalAlerts(ctx, terminal)
		}

		if terminals.Next == nil {
			break
		}

		page++
	}

	monitor.UpdateSnapshot(allTerminals)
	monitor.PruneAlertState(allTerminals)

	log.Printf(
		"Terminal check completed | Checked: %d | Issues: %d",
		totalChecked,
		totalIssues,
	)
}

func parseAPIError(res *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil {
		return fmt.Errorf("unexpected status %d (failed to read body: %w)", res.StatusCode, err)
	}

	var apiErr apiErrorResponse
	if err := json.Unmarshal(body, &apiErr); err == nil {
		if apiErr.Detail != "" {
			return fmt.Errorf("unexpected status %d: %s", res.StatusCode, apiErr.Detail)
		}
		if apiErr.Terminals.Terminals != "" {
			return fmt.Errorf("unexpected status %d: %s", res.StatusCode, apiErr.Terminals.Terminals)
		}
	}

	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(res.StatusCode)
	}
	return fmt.Errorf("unexpected status %d: %s", res.StatusCode, msg)
}

func getTerminals(ctx context.Context, baseURL, token string, page, limit int) (*TerminalResponse, error) {
	params := url.Values{}
	params.Add("limit", fmt.Sprintf("%d", limit))
	params.Add("page", fmt.Sprintf("%d", page))

	parsedURL := fmt.Sprintf("%s/iclock/api/terminals/?%s", baseURL, params.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", fmt.Sprintf("Token %s", token))

	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, parseAPIError(res)
	}

	var terminals TerminalResponse
	if err := json.NewDecoder(res.Body).Decode(&terminals); err != nil {
		return nil, err
	}
	return &terminals, nil
}

func getToken(ctx context.Context, baseURL, username, password string) (string, error) {
	input := struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{
		Username: username,
		Password: password,
	}

	jsonData, err := json.Marshal(input)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/api-token-auth/", baseURL), bytes.NewReader(jsonData))
	if err != nil {
		return "", err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	res, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return "", parseAPIError(res)
	}

	var token struct {
		Token string `json:"token"`
	}

	if err := json.NewDecoder(res.Body).Decode(&token); err != nil {
		return "", err
	}

	return token.Token, nil
}

func rebootTerminals(ctx context.Context, baseURL, token string, terminalIDs []int) (*RebootResponse, error) {
	if len(terminalIDs) == 0 {
		return nil, fmt.Errorf("at least one terminal ID is required")
	}

	payload := RebootRequest{
		Terminals: terminalIDs,
	}

	jsonData, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal reboot request: %w", err)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		fmt.Sprintf("%s/iclock/api/terminals/reboot/", baseURL),
		bytes.NewReader(jsonData),
	)
	if err != nil {
		return nil, fmt.Errorf("create reboot request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", fmt.Sprintf("Token %s", token))

	res, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, parseAPIError(res)
	}

	var result RebootResponse
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode reboot response: %w", err)
	}

	return &result, nil
}
