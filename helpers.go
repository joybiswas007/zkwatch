package main

import (
	"context"
	"fmt"
	"log"
)

type TerminalResponse struct {
	Count    int        `json:"count"`
	Next     *string    `json:"next,omitempty"`
	Previous *string    `json:"previous,omitempty"`
	Msg      string     `json:"msg"`
	Code     int        `json:"code"`
	Data     []Terminal `json:"data"`
}

type Terminal struct {
	ID               int    `json:"id"`
	SN               string `json:"sn"`
	IPAddress        string `json:"ip_address"`
	Alias            string `json:"alias"`
	TerminalName     string `json:"terminal_name"`
	FWVer            string `json:"fw_ver"`
	PushVer          string `json:"push_ver"`
	State            string `json:"state"`
	TerminalTZ       int    `json:"terminal_tz"`
	Area             Area   `json:"area"`
	LastActivity     string `json:"last_activity"`
	UserCount        int    `json:"user_count"`
	FPCount          int    `json:"fp_count"`
	FaceCount        int    `json:"face_count"`
	PalmCount        int    `json:"palm_count"`
	TransactionCount int    `json:"transaction_count"`
	PushTime         string `json:"push_time"`
	TransferTime     string `json:"transfer_time"`
	TransferInterval int    `json:"transfer_interval"`
	IsAttendance     int    `json:"is_attendance"`
	AreaName         string `json:"area_name"`
}

type Area struct {
	ID       int    `json:"id"`
	AreaCode string `json:"area_code"`
	AreaName string `json:"area_name"`
}

type RebootRequest struct {
	Terminals []int `json:"terminals"`
}

type RebootResponse struct {
	Detail string `json:"detail"`
}

type apiErrorResponse struct {
	Detail    string `json:"detail"`
	Terminals struct {
		Terminals string `json:"terminals"`
	} `json:"terminals"`
}

func (t Terminal) StatusLabel() string {
	switch t.State {
	case "1":
		return "Online"
	case "3":
		return "Down"
	default:
		if t.State == "" {
			return "Unknown"
		}
		return fmt.Sprintf("Unknown (%s)", t.State)
	}
}

func (t Terminal) StatusEmoji() string {
	switch t.State {
	case "1":
		return "🟢"
	case "3":
		return "🔴"
	default:
		return "⚪"
	}
}

func formatGMTOffset(offset int) string {
	if offset < 0 {
		return fmt.Sprintf("GMT%d", offset)
	}
	return fmt.Sprintf("GMT+%d", offset)
}

func (t Terminal) IsDown() bool {
	return t.State == "3"
}

func gracefulShutdown(ctx context.Context, stop context.CancelFunc, workerDone <-chan struct{}) {
	// Block until an interrupt signal is received
	<-ctx.Done()

	// Restore default signal behavior so a second signal forces immediate exit
	stop()

	log.Println("Shutdown signal received. Shutting down gracefully...")

	// Wait for active work to finish, up to ShutdownTimeout
	shutdownCtx, shutdownCancel := context.WithTimeout(
		context.Background(),
		ShutdownTimeout,
	)
	defer shutdownCancel()

	select {
	case <-workerDone:
		log.Println("Graceful shutdown complete")
	case <-shutdownCtx.Done():
		log.Println("Shutdown timed out, forcing exit")
	}

	log.Println("Application exiting")
}
