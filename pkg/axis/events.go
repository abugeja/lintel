package axis

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/icholy/digest"
)

// Event is one VAPIX event notification.
type Event struct {
	Topic  string
	Active bool // from data.active / state / triggered ...
	Known  bool // false if the event carried no recognisable state
	Data   map[string]string
}

var truthy = map[string]bool{"1": true, "true": true, "on": true, "yes": true, "active": true}

func parseActive(data map[string]string) (active, known bool) {
	for _, k := range []string{"active", "state", "State", "triggered", "status", "Status"} {
		if v, ok := data[k]; ok {
			return truthy[strings.ToLower(v)], true
		}
	}
	return false, false
}

// Events subscribes to topic filters (e.g.
// "tnsaxis:CameraApplicationPlatform/ObjectAnalytics/Device1Scenario1") over
// the VAPIX WebSocket event stream and calls fn for each notification. It
// reconnects until ctx ends.
func (c *Camera) Events(ctx context.Context, topics []string, fn func(Event)) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := c.events(ctx, topics, fn)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		if Debug != nil {
			Debug("axis: event stream ended: %v (retry in %s)", err, backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (c *Camera) events(ctx context.Context, topics []string, fn func(Event)) error {
	wsURL := fmt.Sprintf("ws://%s/vapix/ws-data-stream?sources=events", c.Host)
	conn, err := c.dialWS(ctx, wsURL)
	if err != nil {
		// Some firmware rejects digest on the upgrade; use a session token.
		token, terr := c.wsSession(ctx)
		if terr != nil {
			return fmt.Errorf("%v (wssession: %v)", err, terr)
		}
		conn, _, err = websocket.DefaultDialer.DialContext(ctx,
			strings.Replace(wsURL, "?sources=", "?wssession="+url.QueryEscape(token)+"&sources=", 1), nil)
		if err != nil {
			return err
		}
	}
	defer conn.Close()
	// Close on ctx end, and release the watcher when this attempt returns: the
	// stream reconnects after every quiet five minutes, so a plain goroutine
	// waiting on ctx would be left behind each time.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	filters := make([]map[string]string, 0, len(topics))
	for _, t := range topics {
		filters = append(filters, map[string]string{"topicFilter": t})
	}
	if err := conn.WriteJSON(map[string]any{
		"apiVersion": "1.0",
		"method":     "events:configure",
		"params":     map[string]any{"eventFilterList": filters},
	}); err != nil {
		return err
	}

	for {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		var msg struct {
			Method string `json:"method"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Params struct {
				Notification struct {
					Topic   string `json:"topic"`
					Message struct {
						Source map[string]string `json:"source"`
						Key    map[string]string `json:"key"`
						Data   map[string]string `json:"data"`
					} `json:"message"`
				} `json:"notification"`
			} `json:"params"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			return err
		}
		if msg.Error != nil {
			return fmt.Errorf("axis: %s: %d %s", msg.Method, msg.Error.Code, msg.Error.Message)
		}
		if msg.Method != "events:notify" {
			continue
		}
		n := msg.Params.Notification
		active, known := parseActive(n.Message.Data)
		fn(Event{Topic: n.Topic, Active: active, Known: known, Data: n.Message.Data})
	}
}

// dialWS performs the WebSocket upgrade with HTTP digest authentication.
func (c *Camera) dialWS(ctx context.Context, wsURL string) (*websocket.Conn, error) {
	if c.Basic {
		h := http.Header{}
		req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
		req.SetBasicAuth(c.User, c.Password)
		h.Set("Authorization", req.Header.Get("Authorization"))
		conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, h)
		return conn, err
	}
	conn, res, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
	if err == nil {
		return conn, nil
	}
	if res == nil || res.StatusCode != http.StatusUnauthorized {
		return nil, err
	}
	chal, err := digest.ParseChallenge(res.Header.Get("WWW-Authenticate"))
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(wsURL)
	cred, err := digest.Digest(chal, digest.Options{
		Method: http.MethodGet, URI: u.RequestURI(), Count: 1,
		Username: c.User, Password: c.Password,
	})
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Authorization", cred.String())
	conn, _, err = websocket.DefaultDialer.DialContext(ctx, wsURL, h)
	return conn, err
}

func (c *Camera) wsSession(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s/axis-cgi/wssession.cgi", c.Host), nil)
	if err != nil {
		return "", err
	}
	res, err := c.client().Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil {
		return "", err
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("wssession: %s", res.Status)
	}
	return strings.TrimSpace(string(b)), nil
}

// Scenario is a motion source on the camera: an AXIS Object Analytics
// scenario, or an AXIS Video Motion Detection profile.
type Scenario struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Devices []struct {
		ID int `json:"id"`
	} `json:"devices"`

	topic string // set for sources other than AOA scenarios
}

// Topic is the event topic filter for the source.
func (s Scenario) Topic() string {
	if s.topic != "" {
		return s.topic
	}
	dev := 1
	if len(s.Devices) > 0 && s.Devices[0].ID > 0 {
		dev = s.Devices[0].ID
	}
	return fmt.Sprintf("tnsaxis:CameraApplicationPlatform/ObjectAnalytics/Device%dScenario%d", dev, s.ID)
}

// Scenarios lists the camera's motion sources: Object Analytics scenarios,
// then Video Motion Detection profiles (VMD reports any movement in its
// area, where AOA scenarios need a line crossing or an object to linger).
// It fails only if neither application answers.
func (c *Camera) Scenarios(ctx context.Context) ([]Scenario, error) {
	aoa, errAOA := c.aoaScenarios(ctx)
	vmd, errVMD := c.vmdProfiles(ctx)
	if errAOA != nil && errVMD != nil {
		return nil, errAOA
	}
	return append(aoa, vmd...), nil
}

// vmdProfiles lists AXIS Video Motion Detection 4 profiles.
func (c *Camera) vmdProfiles(ctx context.Context) ([]Scenario, error) {
	body := strings.NewReader(`{"apiVersion":"1.4","method":"getConfiguration"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://%s/local/vmd/control.cgi", c.Host), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Data struct {
			Profiles []struct {
				UID    int    `json:"uid"`
				Name   string `json:"name"`
				Camera int    `json:"camera"`
			} `json:"profiles"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, fmt.Errorf("axis: vmd: %s", out.Error.Message)
	}
	var list []Scenario
	for _, p := range out.Data.Profiles {
		cam := max(p.Camera, 1)
		list = append(list, Scenario{
			ID: p.UID, Name: "Motion detection: " + p.Name, Type: "vmd",
			topic: fmt.Sprintf("tnsaxis:CameraApplicationPlatform/VMD/Camera%dProfile%d", cam, p.UID),
		})
	}
	return list, nil
}

// aoaScenarios lists the configured AOA scenarios.
func (c *Camera) aoaScenarios(ctx context.Context) ([]Scenario, error) {
	body := strings.NewReader(`{"apiVersion":"1.1","method":"getConfiguration"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://%s/local/objectanalytics/control.cgi", c.Host), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out struct {
		Data struct {
			Scenarios []Scenario `json:"scenarios"`
		} `json:"data"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.Error != nil {
		return nil, fmt.Errorf("axis: objectanalytics: %s", out.Error.Message)
	}
	return out.Data.Scenarios, nil
}
