package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// Config is Lintel's settings file (JSON). On the camera the ACAP writes it
// from the app's parameters; elsewhere it is edited by hand.
type Config struct {
	Name     string `json:"name"`      // shown in the Home app
	Pin      string `json:"pin"`       // HomeKit setup code, "123-45-678"
	StateDir string `json:"state_dir"` // pairing and hub configuration live here
	HAPPort  int    `json:"hap_port"`  // 0 picks a free port
	WebAddr  string `json:"web_addr"`  // settings page, e.g. ":8090"; empty disables it

	Camera struct {
		Host     string `json:"host"` // "127.0.0.1" on the camera itself
		User     string `json:"user"`
		Password string `json:"password"`
		Model    string `json:"model"`
		Serial   string `json:"serial"`
		Firmware string `json:"firmware"`
	} `json:"camera"`

	// MotionTopics are VAPIX event topic filters that drive the HomeKit motion
	// sensor, e.g. an AXIS Object Analytics scenario. Empty: all AOA scenarios.
	MotionTopics []string `json:"motion_topics"`
	// MotionHoldSeconds clears motion if the camera never reports it ended.
	MotionHoldSeconds int `json:"motion_hold_seconds"`

	// FPS is the camera's capture rate (25 for 50 Hz, 30 for 60 Hz).
	FPS int `json:"fps"`
}

func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.defaults()
	return c, c.validate()
}

func (c *Config) defaults() {
	if c.Name == "" {
		c.Name = "Lintel Camera"
	}
	if c.StateDir == "" {
		c.StateDir = "state"
	}
	if c.Camera.Model == "" {
		c.Camera.Model = "Axis camera"
	}
	if c.Camera.Serial == "" {
		c.Camera.Serial = "lintel"
	}
	if c.Camera.Firmware == "" {
		c.Camera.Firmware = "1.0.0"
	}
	if c.MotionHoldSeconds == 0 {
		c.MotionHoldSeconds = 60
	}
	if c.FPS == 0 {
		c.FPS = 25
	}
}

func (c *Config) validate() error {
	var errs []string
	if c.Camera.Host == "" {
		errs = append(errs, "camera.host is required")
	}
	if len(strings.ReplaceAll(c.Pin, "-", "")) != 8 {
		errs = append(errs, `pin must be 8 digits, e.g. "123-45-678"`)
	}
	if c.FPS != 25 && c.FPS != 30 {
		errs = append(errs, "fps must be 25 or 30")
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
