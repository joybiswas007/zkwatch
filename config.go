// Package config provides application configuration management using Viper.
package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/spf13/viper"
)

var configMu sync.RWMutex

// Config holds all configuration values for the application.
// Values are loaded via Viper and validated using go-playground/validator.
type Config struct {
	ZK  ZK  `mapstructure:"zk" validate:"required"`
	Bot Bot `mapstructure:"bot" validate:"required"`
}

type ZK struct {
	Token            string        `mapstructure:"token"`
	URL              string        `mapstructure:"url" validate:"required,url"`
	Port             int           `mapstructure:"port" validate:"required,min=1,max=65535"`
	Username         string        `mapstructure:"username" validate:"required"`
	Password         string        `mapstructure:"password" validate:"required"`
	ExpectedTimezone *int          `mapstructure:"expected_timezone" validate:"required,min=-12,max=14"`
	CheckInterval    time.Duration `mapstructure:"check_interval" validate:"required,gt=0"`
}

// ExpectedTZ returns the configured expected GMT timezone offset.
func (z ZK) ExpectedTZ() int {
	if z.ExpectedTimezone == nil {
		return 0
	}
	return *z.ExpectedTimezone
}

// BaseURL returns the combined base URL and port without a trailing slash.
func (z ZK) BaseURL() string {
	return fmt.Sprintf("%s:%d", strings.TrimRight(z.URL, "/"), z.Port)
}

type Bot struct {
	Token   string  `mapstructure:"token" validate:"required"`
	Sudoers []int64 `mapstructure:"sudoers" validate:"required"`
	GroupID int64   `mapstructure:"group_id" validate:"required"`
}

// Init reads in config file and ENV variables if set.
func Init(cfgFile string) {
	if cfgFile != "" {
		// Use config file from the flag.
		viper.SetConfigFile(cfgFile)
	} else {
		// Find working directory.
		pwd, err := os.Getwd()
		if err != nil {
			panic(err)
		}

		// Search config in pwd directory with name ".zkwatch" (without extension).
		viper.AddConfigPath(pwd)
		viper.SetConfigType("yaml")
		viper.SetConfigName(".zkwatch")
	}

	viper.AutomaticEnv() // read in environment variables that match

	// If a config file is found, read it in.
	if err := viper.ReadInConfig(); err == nil {
		fmt.Fprintln(os.Stderr, "Using config file:", viper.ConfigFileUsed())
	}
}

// GetAll unmarshals all loaded configuration into a Config struct.
// It returns the populated Config or an error if unmarshaling fails.
func GetAll() (Config, error) {
	var config Config

	// Use Viper to unmarshal configuration values into the config struct
	if err := viper.Unmarshal(&config); err != nil {
		return Config{}, err
	}

	validate := validator.New(validator.WithRequiredStructEnabled())

	if err := validate.Struct(&config); err != nil {
		return Config{}, err
	}

	return config, nil
}

// GetZKToken returns the current ZKTeco API token from Viper.
func GetZKToken() string {
	configMu.RLock()
	defer configMu.RUnlock()
	return viper.GetString("zk.token")
}

// SaveZKToken persists the ZKTeco API token to the loaded config file.
func SaveZKToken(token string) error {
	configMu.Lock()
	defer configMu.Unlock()
	viper.Set("zk.token", token)
	return viper.WriteConfig()
}
