// Package acap adapts Lintel to running as an ACAP application on the camera:
// it fetches a VAPIX service account over D-Bus and reads the app's own
// parameters through param.cgi, without the C SDK.
//
// Facts from Axis' ACAP 12 docs ("VAPIX access for ACAP applications",
// "Configure application user", "Supported APIs"):
//   - credentials come from com.axis.HTTPConf1 on the system bus, have admin
//     access, are only valid on the local virtual host 127.0.0.12, do not
//     survive a reboot and must never be written to disk;
//   - application parameters live under root.<AppName> and are readable via
//     param.cgi.
package acap

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// VAPIXHost is the local virtual host the service account works on.
const VAPIXHost = "127.0.0.12"

// Credentials asks the camera for a VAPIX service account for user.
func Credentials(ctx context.Context, user string) (username, password string, err error) {
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return "", "", fmt.Errorf("acap: system bus: %w", err)
	}
	defer conn.Close()
	obj := conn.Object("com.axis.HTTPConf1", "/com/axis/HTTPConf1/VAPIXServiceAccounts1")
	var creds string
	err = obj.CallWithContext(ctx, "com.axis.HTTPConf1.VAPIXServiceAccounts1.GetCredentials", 0, user).Store(&creds)
	if err != nil {
		return "", "", fmt.Errorf("acap: GetCredentials: %w", err)
	}
	u, p, ok := strings.Cut(creds, ":")
	if !ok {
		return "", "", fmt.Errorf("acap: unexpected credentials format")
	}
	return u, p, nil
}

// Params reads root.<app>.* through param.cgi and returns them without the
// prefix (e.g. "Name" -> "Front Camera").
func Params(ctx context.Context, app, user, password string) (map[string]string, error) {
	q := url.Values{"action": {"list"}, "group": {"root." + app}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://"+VAPIXHost+"/axis-cgi/param.cgi?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(user, password)
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("acap: param.cgi: %s", res.Status)
	}
	return parseParams(res.Body, "root."+app+".")
}

func parseParams(r io.Reader, prefix string) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "# Error") {
			return nil, fmt.Errorf("acap: param.cgi: %s", line)
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(k, prefix) {
			continue
		}
		out[strings.TrimPrefix(k, prefix)] = v
	}
	return out, sc.Err()
}

// DeviceInfo is the camera's identity from basicdeviceinfo.cgi.
type DeviceInfo struct {
	Model    string `json:"ProdNbr"`
	Serial   string `json:"SerialNumber"`
	Firmware string `json:"Version"`
}

// Info reads the camera's model, serial number and firmware version.
func Info(ctx context.Context, user, password string) (DeviceInfo, error) {
	body := strings.NewReader(`{"apiVersion":"1.0","method":"getAllProperties"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+VAPIXHost+"/axis-cgi/basicdeviceinfo.cgi", body)
	if err != nil {
		return DeviceInfo{}, err
	}
	req.SetBasicAuth(user, password)
	req.Header.Set("Content-Type", "application/json")
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	res, err := c.Do(req)
	if err != nil {
		return DeviceInfo{}, err
	}
	defer res.Body.Close()
	var out struct {
		Data struct {
			PropertyList DeviceInfo `json:"propertyList"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return DeviceInfo{}, err
	}
	return out.Data.PropertyList, nil
}

// SetParam updates root.<app>.<name> through param.cgi.
func SetParam(ctx context.Context, app, user, password, name, value string) error {
	q := url.Values{"action": {"update"}, "root." + app + "." + name: {value}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://"+VAPIXHost+"/axis-cgi/param.cgi?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(user, password)
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(string(body)), "OK") {
		return fmt.Errorf("acap: param.cgi update: %s %s", res.Status, strings.TrimSpace(string(body)))
	}
	return nil
}
