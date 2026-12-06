package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/abugeja/lintel/pkg/acap"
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

// acapConfig builds the configuration on the camera from the app's
// parameters (set on the app's settings in the Axis web interface).
func acapConfig(ctx context.Context) (*Config, error) {
	user, pass, err := acap.Credentials(ctx, "lintel")
	if err != nil {
		return nil, err
	}
	p, err := acap.Params(ctx, "Lintel", user, pass)
	if err != nil {
		return nil, err
	}
	c := &Config{
		Name:     p["Name"],
		Pin:      p["Pin"],
		StateDir: "localdata",
		WebAddr:  "127.0.0.1:8090", // reached through the camera's reverse proxy
	}
	c.Camera.Host = acap.VAPIXHost
	c.Camera.User, c.Camera.Password = user, pass
	c.Camera.Model = p["Model"]
	c.Camera.Serial = p["Serial"]
	for _, t := range strings.Split(p["MotionTopics"], ",") {
		if t = strings.TrimSpace(t); t != "" {
			c.MotionTopics = append(c.MotionTopics, t)
		}
	}
	if v, err := strconv.Atoi(p["FPS"]); err == nil {
		c.FPS = v
	}
	c.defaults()
	return c, c.validate()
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
