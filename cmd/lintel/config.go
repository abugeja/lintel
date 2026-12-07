package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/abugeja/lintel/pkg/acap"
)

// Config is Lintel's settings file (JSON). On the camera the ACAP writes it
// from the app's parameters; elsewhere it is edited by hand.
type Config struct {
	Name     string `json:"name"`      // shown in the Home app
	Pin      string `json:"pin"`       // HomeKit setup code, "123-45-678"
	StateDir string `json:"state_dir"` // pairing and hub configuration live here
	HAPPort  int    `json:"hap_port"`  // 0 picks a free port
	WebAddr  string `json:"web_addr"`  // settings page, e.g. "127.0.0.1:8090"; empty disables it
	// WebHosts are extra host names the settings page answers to on a PC,
	// besides IP addresses, localhost, single-label and .local names.
	WebHosts []string `json:"web_hosts,omitempty"`

	onCamera bool // running as the ACAP app

	Camera struct {
		Host      string   `json:"host"`
		RTSPHosts []string `json:"rtsp_hosts,omitempty"` // optional media hosts to try in order ("ws://host" tunnels)
		Basic     bool     `json:"basic,omitempty"`      // HTTP Basic instead of Digest
		User      string   `json:"user"`
		Password  string   `json:"password"`
		Model     string   `json:"model"`
		Serial    string   `json:"serial"`
		Firmware  string   `json:"firmware"`
	} `json:"camera"`

	// MotionTopics are VAPIX event topic filters that drive the HomeKit motion
	// sensor, e.g. an AXIS Object Analytics scenario. Empty: all AOA scenarios.
	MotionTopics []string `json:"motion_topics"`
	// MotionHoldSeconds clears motion if the camera never reports it ended.
	MotionHoldSeconds int `json:"motion_hold_seconds"`

	// FPS is the frame rate of the 4K and 1080p tiers: the capture rate (25
	// for 50 Hz, 30 for 60 Hz) or lower. The camera's encoder has a fixed 4K
	// budget, so a second 4K client such as an NVR needs Lintel below it.
	FPS int `json:"fps"`

	// Audio forwards the camera's microphone (Opus, encoded by the camera) to
	// live and remote viewers. Enable audio on the camera first.
	Audio bool `json:"audio"`

	// Debug logs every HomeKit request.
	Debug bool `json:"debug"`

	// saveMotionTopics persists a choice made on the settings page.
	saveMotionTopics func([]string) error
}

// motionFile holds the settings page's motion choice when not on a camera.
const motionFile = "motion_topics.json"

// loadMotionOverride applies a choice saved from the settings page and
// arranges for later choices to be saved there too.
func (c *Config) loadMotionOverride() {
	path := filepath.Join(c.StateDir, motionFile)
	if b, err := os.ReadFile(path); err == nil {
		var t []string
		if json.Unmarshal(b, &t) == nil {
			c.MotionTopics = t
		}
	}
	c.saveMotionTopics = func(t []string) error {
		b, _ := json.Marshal(t)
		if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, b, 0o600)
	}
}

// acapConfig builds the configuration on the camera from the app's
// parameters (set on the app's settings in the Axis web interface).
func acapConfig(ctx context.Context) (*Config, error) {
	user, pass, err := acap.Credentials(ctx, "lintel")
	if err != nil {
		return nil, err
	}
	// The parameter group follows the app name; accept either spelling.
	group := "lintel"
	p, err := acap.Params(ctx, group, user, pass)
	if err != nil || len(p) == 0 {
		group = "Lintel"
		p, err = acap.Params(ctx, group, user, pass)
	}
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
	c.Camera.RTSPHosts = []string{"ws://" + acap.VAPIXHost, acap.VAPIXHost, "127.0.0.1"}
	c.Camera.Basic = true
	c.Camera.User, c.Camera.Password = user, pass
	if info, err := acap.Info(ctx, user, pass); err == nil {
		c.Camera.Model, c.Camera.Serial, c.Camera.Firmware = info.Model, info.Serial, info.Firmware
	}
	if c.Pin == "" {
		if c.Pin, err = storedPin(c.StateDir); err != nil {
			return nil, err
		}
	}
	for _, t := range strings.Split(p["MotionTopics"], ",") {
		if t = strings.TrimSpace(t); t != "" {
			c.MotionTopics = append(c.MotionTopics, t)
		}
	}
	// The app parameter stays the one source of truth on the camera.
	c.saveMotionTopics = func(t []string) error {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return acap.SetParam(c, group, user, pass, "MotionTopics", strings.Join(t, ","))
	}
	c.Audio = strings.EqualFold(p["Audio"], "yes")
	c.Debug = strings.EqualFold(p["Debug"], "yes")
	if v, err := strconv.Atoi(p["FPS"]); err == nil {
		c.FPS = v
	}
	c.defaults()
	return c, c.validate()
}

// storedPin returns the setup code kept in dir, creating a random one the
// first time, so a camera never ships with a guessable default code.
func storedPin(dir string) (string, error) {
	path := filepath.Join(dir, "pin")
	if b, err := os.ReadFile(path); err == nil {
		return strings.TrimSpace(string(b)), nil
	}
	pin := randomPin()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return pin, os.WriteFile(path, []byte(pin+"\n"), 0o600)
}

// randomPin returns an 8-digit setup code that HomeKit accepts (not trivial).
func randomPin() string {
	bad := map[string]bool{"00000000": true, "11111111": true, "22222222": true, "33333333": true,
		"44444444": true, "55555555": true, "66666666": true, "77777777": true, "88888888": true,
		"99999999": true, "12345678": true, "87654321": true}
	for {
		var b [4]byte
		_, _ = rand.Read(b[:])
		d := fmt.Sprintf("%08d", binary.BigEndian.Uint32(b[:])%100000000)
		if !bad[d] {
			return d[:3] + "-" + d[3:5] + "-" + d[5:]
		}
	}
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
	c.loadMotionOverride()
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
	if c.FPS < 10 || c.FPS > 30 {
		errs = append(errs, "fps must be 10 to 30")
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
