package main

// "lintel-lab hub" plays a home hub against a running Lintel: it pairs, reads
// the accessory database, enables recording, pulls a real clip and a snapshot
// over HDS, starts live view, then removes its pairing again so the
// accessory is left unpaired for Apple Home.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/hap"
	gohds "github.com/AlexxIT/go2rtc/pkg/hap/hds"
	"github.com/AlexxIT/go2rtc/pkg/mdns"
	pionsrtp "github.com/pion/srtp/v3"

	"github.com/abugeja/lintel/pkg/opack"
)

type hubClient struct {
	c   *hap.Client
	ids map[string]uint64
}

func (h *hubClient) put(body string) (int, map[string]any) {
	res, err := h.c.Put("/characteristics", "application/hap+json", strings.NewReader(body))
	if err != nil {
		log.Fatalf("put: %v", err)
	}
	b, _ := io.ReadAll(res.Body)
	var v map[string]any
	_ = json.Unmarshal(b, &v)
	return res.StatusCode, v
}

func (h *hubClient) write(svc, char string, value []byte, resp bool) []byte {
	iid := h.ids[svc+"/"+char]
	code, v := h.put(fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":%q,"r":%v}]}`,
		iid, base64.StdEncoding.EncodeToString(value), resp))
	if !resp {
		if code != 204 {
			log.Fatalf("write %s/%s: %d %v", svc, char, code, v)
		}
		return nil
	}
	item := v["characteristics"].([]any)[0].(map[string]any)
	b, _ := base64.StdEncoding.DecodeString(fmt.Sprint(item["value"]))
	return b
}

func (h *hubClient) read(svc, char string) []byte {
	res, err := h.c.Get(fmt.Sprintf("/characteristics?id=1.%d", h.ids[svc+"/"+char]))
	if err != nil {
		log.Fatal(err)
	}
	var v struct {
		C []struct {
			Value string `json:"value"`
		} `json:"characteristics"`
	}
	_ = json.NewDecoder(res.Body).Decode(&v)
	b, _ := base64.StdEncoding.DecodeString(v.C[0].Value)
	return b
}

func tlv(typ byte, v []byte) []byte { return append([]byte{typ, byte(len(v))}, v...) }

func parseTLV(b []byte) map[byte][]byte {
	out := map[byte][]byte{}
	for len(b) >= 2 && len(b) >= 2+int(b[1]) {
		out[b[0]] = append(out[b[0]], b[2:2+int(b[1])]...)
		b = b[2+int(b[1]):]
	}
	return out
}

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

// selectedRecording is what a hub writes: 1080p30 H.264 main, 4 s fragments.
func selectedRecording() []byte {
	container := append(tlv(1, []byte{0}), tlv(2, tlv(1, le32(4000)))...)
	gen := append(append(tlv(1, le32(4000)), tlv(2, binary.LittleEndian.AppendUint64(nil, 1))...), tlv(3, container)...)
	vp := append(append(append(tlv(1, []byte{1}), tlv(2, []byte{2})...), tlv(3, le32(2000))...), tlv(4, le32(4000))...)
	va := append(append(tlv(1, binary.LittleEndian.AppendUint16(nil, 1920)), tlv(2, binary.LittleEndian.AppendUint16(nil, 1080))...), tlv(3, []byte{30})...)
	vid := append(append(tlv(1, []byte{0}), tlv(2, vp)...), tlv(3, va)...)
	ap := append(append(append(tlv(1, []byte{1}), tlv(2, []byte{0})...), tlv(3, []byte{3})...), tlv(4, le32(64))...)
	aud := append(tlv(1, []byte{0}), tlv(2, ap)...)
	return append(append(tlv(1, gen), tlv(2, vid)...), tlv(3, aud)...)
}

func hub() {
	fs := flag.NewFlagSet("hub", flag.ExitOnError)
	addr := fs.String("addr", "", "accessory host:port (default: discover over mDNS)")
	id := fs.String("id", "", "accessory device id when -addr is given")
	pin := fs.String("pin", "314-15-926", "setup code")
	secs := fs.Int("t", 12, "seconds of recording to pull")
	out := fs.String("out", "hubclip.mp4", "where to write the clip")
	_ = fs.Parse(os.Args[2:])

	deviceID := *id
	if *addr == "" {
		log.Printf("browsing for an unpaired HomeKit camera...")
		_ = mdns.Discovery(mdns.ServiceHAP, func(e *mdns.ServiceEntry) bool {
			if e.Info[hap.TXTCategory] == hap.CategoryCamera && e.Info[hap.TXTStatusFlags] == hap.StatusNotPaired && strings.Contains(e.Name, "Camera") {
				*addr = net.JoinHostPort(e.IP.String(), fmt.Sprint(e.Port))
				deviceID = e.Info[hap.TXTDeviceID]
				log.Printf("found %q at %s (%s, c#=%s)", e.Name, *addr, deviceID, e.Info[hap.TXTConfigNumber])
				return true
			}
			return false
		})
		if *addr == "" {
			log.Fatal("no unpaired camera found")
		}
	}

	t0 := time.Now()
	paired, err := hap.Pair(fmt.Sprintf("homekit://%s?device_id=%s&pin=%s", *addr, deviceID, strings.ReplaceAll(*pin, "-", "")))
	if err != nil {
		log.Fatalf("pair: %v", err)
	}
	_ = paired.Close()
	log.Printf("PASS pair-setup (%s)", time.Since(t0).Round(time.Millisecond))
	c := &hap.Client{DeviceAddress: *addr, DeviceID: paired.DeviceID, DevicePublic: paired.DevicePublic,
		ClientID: paired.ClientID, ClientPrivate: paired.ClientPrivate}
	if err := c.Dial(); err != nil {
		log.Fatalf("pair-verify: %v", err)
	}
	h := &hubClient{c: c, ids: map[string]uint64{}}
	defer func() {
		// Leave the accessory unpaired for Apple Home.
		if err := c.DeletePairing(paired.ClientID); err != nil {
			log.Printf("WARN remove pairing: %v", err)
		} else {
			log.Printf("PASS pairing removed; accessory is unpaired again")
		}
	}()
	log.Printf("PASS pair-verify, encrypted session up")

	res, err := c.Get("/accessories")
	if err != nil {
		log.Fatal(err)
	}
	if raw, err := io.ReadAll(res.Body); err == nil {
		_ = os.WriteFile("accessories.json", raw, 0o644)
		res.Body = io.NopCloser(bytes.NewReader(raw))
	}
	var db struct {
		A []struct {
			S []struct {
				Type string `json:"type"`
				C    []struct {
					IID  uint64 `json:"iid"`
					Type string `json:"type"`
				} `json:"characteristics"`
			} `json:"services"`
		} `json:"accessories"`
	}
	if err := json.NewDecoder(res.Body).Decode(&db); err != nil {
		log.Fatal(err)
	}
	var svcs []string
	for _, s := range db.A[0].S {
		svcs = append(svcs, s.Type)
		for _, ch := range s.C {
			h.ids[s.Type+"/"+ch.Type] = ch.IID
		}
	}
	log.Printf("PASS accessory database: services %s", strings.Join(svcs, " "))

	// Recording: iOS 27 hubs only switch Active on; legacy accessories
	// also take a selected configuration.
	if _, legacy := h.ids["204/209"]; legacy {
		h.write("204", "209", selectedRecording(), false)
	}
	h.put(fmt.Sprintf(`{"characteristics":[{"aid":1,"iid":%d,"value":1}]}`, h.ids["204/B0"]))
	log.Printf("PASS recording configured and enabled")

	// HDS.
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	resp := parseTLV(h.write("129", "131", append(append(tlv(1, []byte{0}), tlv(2, []byte{0})...), tlv(3, salt)...), true))
	port := binary.LittleEndian.Uint16(parseTLV(resp[2])[1])
	host, _, _ := net.SplitHostPort(*addr)
	nc, err := net.Dial("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	if err != nil {
		log.Fatalf("hds dial: %v", err)
	}
	hc := c.Conn.(*hap.Conn)
	stream, err := gohds.NewConn(nc, hc.SharedKey, string(append(salt, resp[3]...)), true)
	if err != nil {
		log.Fatal(err)
	}
	defer stream.Close()
	send := func(header, msg map[string]any) {
		hb, _ := opack.Marshal(header)
		mb, _ := opack.Marshal(msg)
		if _, err := stream.Write(append(append([]byte{byte(len(hb))}, hb...), mb...)); err != nil {
			log.Fatal(err)
		}
	}
	buf := make([]byte, 1<<20)
	recv := func(timeout time.Duration) (map[string]any, map[string]any) {
		_ = stream.SetReadDeadline(time.Now().Add(timeout))
		n, err := stream.Read(buf)
		if err != nil {
			log.Fatalf("hds read: %v", err)
		}
		hv, _ := opack.Unmarshal(buf[1 : 1+int(buf[0])])
		mv, _ := opack.Unmarshal(buf[1+int(buf[0]) : n])
		return hv.(map[string]any), mv.(map[string]any)
	}
	send(map[string]any{"protocol": "control", "request": "hello", "id": opack.Int64(1)}, map[string]any{})
	recv(5 * time.Second)
	log.Printf("PASS HDS connected")

	// Snapshot over HDS (iOS 27 tiles).
	send(map[string]any{"protocol": "dataSend", "request": "open", "id": opack.Int64(2)},
		map[string]any{"target": "controller", "type": "ipcamera.snapshot", "streamId": 9})
	recv(5 * time.Second)
	var jpeg []byte
	for {
		_, m := recv(15 * time.Second)
		p := m["packets"].([]any)[0].(map[string]any)
		jpeg = append(jpeg, p["data"].([]byte)...)
		if m["endOfStream"] == true {
			break
		}
	}
	_ = os.WriteFile("hubsnapshot.jpg", jpeg, 0o644)
	log.Printf("PASS HDS snapshot: %d bytes JPEG (hubsnapshot.jpg)", len(jpeg))

	// Recording.
	send(map[string]any{"protocol": "dataSend", "request": "open", "id": opack.Int64(3)},
		map[string]any{"target": "controller", "type": "ipcamera.recording", "streamId": 7, "reason": "motion"})
	if hdr, m := recv(5 * time.Second); hdr["status"] != int64(0) {
		log.Fatalf("recording refused: %v %v", hdr, m)
	}
	var clip []byte
	frags := 0
	deadline := time.Now().Add(time.Duration(*secs) * time.Second)
	for {
		_, m := recv(10 * time.Second)
		p := m["packets"].([]any)[0].(map[string]any)
		meta := p["metadata"].(map[string]any)
		clip = append(clip, p["data"].([]byte)...)
		if meta["isLastDataChunk"] != true {
			continue // keep reading until the fragment is complete
		}
		if meta["dataType"] == "mediaFragment" {
			frags++
		}
		if time.Now().After(deadline) {
			break
		}
	}
	send(map[string]any{"protocol": "dataSend", "event": "close"}, map[string]any{"streamId": 7, "reason": 0})
	_ = os.WriteFile(*out, clip, 0o644)
	log.Printf("PASS recording: %d fragments, %d bytes (%s)", frags, len(clip), *out)

	// Live view: Setup Endpoints then Start on the 1080p tier.
	udp, err := net.ListenUDP("udp4", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer udp.Close()
	local := c.Conn.LocalAddr().(*net.TCPAddr).IP.String()
	lport := uint16(udp.LocalAddr().(*net.UDPAddr).Port)
	key, msalt := make([]byte, 16), make([]byte, 14)
	_, _ = rand.Read(key)
	_, _ = rand.Read(msalt)
	sid := make([]byte, 16)
	_, _ = rand.Read(sid)
	srtpTLV := append(append(tlv(1, []byte{0}), tlv(2, key)...), tlv(3, msalt)...)
	addrTLV := append(append(append(tlv(1, []byte{0}), tlv(2, []byte(local))...),
		tlv(3, binary.LittleEndian.AppendUint16(nil, lport))...), tlv(4, binary.LittleEndian.AppendUint16(nil, lport))...)
	h.write("8031", "118", append(append(append(tlv(1, sid), tlv(3, addrTLV)...), tlv(4, srtpTLV)...), tlv(5, srtpTLV)...), false)
	se := parseTLV(h.read("8031", "118"))
	ar := parseTLV(se[3])
	camPort := binary.LittleEndian.Uint16(ar[3])
	vs := parseTLV(se[4])
	log.Printf("PASS setup endpoints: accessory %s:%d", ar[2], camPort)
	// Open the local firewall for the camera's replies.
	_, _ = udp.WriteToUDP([]byte{0}, &net.UDPAddr{IP: net.ParseIP(string(ar[2])), Port: int(camPort)})
	ctl := append(append(append(tlv(1, sid), tlv(2, []byte{2})...), tlv(3, le32(2))...), tlv(4, le32(4242))...)
	cr := parseTLV(h.write("8031", "8045", ctl, true))
	if len(cr[2]) != 1 || cr[2][0] != 0 {
		log.Fatalf("start stream status %x", cr[2])
	}
	dec, err := pionsrtp.CreateContext(vs[2], vs[3], pionsrtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		log.Fatal(err)
	}
	pkts, bytes := 0, 0
	end := time.Now().Add(5 * time.Second)
	pbuf := make([]byte, 2048)
	for time.Now().Before(end) {
		_ = udp.SetReadDeadline(end)
		n, _, err := udp.ReadFromUDP(pbuf)
		if err != nil {
			break
		}
		if pbuf[1]&0x7F != 99 {
			continue
		}
		if _, err := dec.DecryptRTP(nil, pbuf[:n], nil); err == nil {
			pkts++
			bytes += n
		}
	}
	h.write("8031", "8045", append(tlv(1, sid), tlv(2, []byte{1})...), true)
	if pkts == 0 {
		log.Printf("FAIL live view: no SRTP received")
	} else {
		log.Printf("PASS live view: %d SRTP packets decrypted in 5 s (%.1f Mbps)", pkts, float64(bytes*8)/5e6)
	}
}
