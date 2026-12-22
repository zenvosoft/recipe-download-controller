package domain

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"zenvosoft.com/recipe-download-controller/internal/platform/audit"
	"zenvosoft.com/recipe-download-controller/internal/platform/store"
)

// controller is a small Modbus TCP server with holding registers.
type controller struct {
	sync.Mutex
	registers map[uint16]uint16
	broken    map[uint16]bool // writes are confirmed but not stored
	refuse    bool            // writes are answered with exception 2
}

func (c *controller) serve(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go c.talk(conn)
		}
	}()
	return ln.Addr().String()
}

func (c *controller) talk(conn net.Conn) {
	defer conn.Close()
	for {
		head := make([]byte, 7)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint16(head[4:])-1)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		start, count := binary.BigEndian.Uint16(body[1:]), binary.BigEndian.Uint16(body[3:])
		var out []byte
		c.Lock()
		switch {
		case body[0] == 3:
			out = []byte{3, byte(2 * count)}
			for i := uint16(0); i < count; i++ {
				out = binary.BigEndian.AppendUint16(out, c.registers[start+i])
			}
		case body[0] == 16 && c.refuse:
			out = []byte{0x90, 2}
		case body[0] == 16:
			for i := uint16(0); i < count; i++ {
				if !c.broken[start+i] {
					c.registers[start+i] = binary.BigEndian.Uint16(body[6+2*i:])
				}
			}
			out = body[:5]
		}
		c.Unlock()
		reply := append([]byte{}, head[:4]...)
		reply = binary.BigEndian.AppendUint16(reply, uint16(len(out)+1))
		reply = append(reply, head[6])
		if _, err := conn.Write(append(reply, out...)); err != nil {
			return
		}
	}
}

func TestEncoding(t *testing.T) {
	for _, c := range []struct {
		value, factor float64
		encoding      string
	}{{180.5, 10, Uint16}, {-12.5, 10, Int16}, {70000, 1, Uint32}, {-70000.25, 100, Int32}, {3.25, 1, Float32}, {-0.5, 2, Float32}} {
		for _, low := range []bool{false, true} {
			w, err := encode(c.value, c.factor, c.encoding, low)
			if err != nil {
				t.Fatalf("%+v: %v", c, err)
			}
			got, err := decode(w, c.factor, c.encoding, low)
			if err != nil || math.Abs(got-c.value) > 1e-6 {
				t.Errorf("%+v low=%v: got %v, %v", c, low, got, err)
			}
		}
	}
	if w, _ := encode(1, 1, Uint32, false); w[0] != 0 || w[1] != 1 {
		t.Errorf("the high word must come first: %v", w)
	}
	for _, c := range []struct {
		value    float64
		encoding string
	}{{65536, Uint16}, {-1, Uint16}, {32768, Int16}, {-1, Uint32}, {1e39, Float32}} {
		if _, err := encode(c.value, 1, c.encoding, false); err == nil {
			t.Errorf("%v must not fit into %s", c.value, c.encoding)
		}
	}
}

func TestClean(t *testing.T) {
	p := Param{Tag: "T1", Kind: Number, Min: 20, Max: 250, Decimals: 1, Unit: "°C"}
	for raw, want := range map[string]string{"180": "180", "180.50": "180.5", " 20 ": "20", "2e2": "200"} {
		if got, problem := p.Clean(raw); got != want || problem != "" {
			t.Errorf("%q: got %q, %q", raw, got, problem)
		}
	}
	for _, raw := range []string{"", "19.9", "250.1", "180.55", "inf", "nan", "0x50", "abc", "1_00"} {
		if got, problem := p.Clean(raw); problem == "" {
			t.Errorf("%q was taken as %q", raw, got)
		}
	}
	s := Param{Tag: "FAN", Kind: Switch}
	if v, _ := s.Clean("On"); v != "1" {
		t.Errorf("On gives %q", v)
	}
}

func TestMatches(t *testing.T) {
	l := Line{Kind: Number, Target: "180.1", Decimals: 1, Tolerance: 0}
	if !l.matches(trim(float64(float32(180.1)))) {
		t.Error("a float32 of the target must agree without tolerance")
	}
	l.Tolerance = 0.5
	for actual, want := range map[string]bool{"180.6": true, "179.6": true, "180.7": false, "179.5": false, "x": false} {
		if l.matches(actual) != want {
			t.Errorf("%s: want %v", actual, want)
		}
	}
}

func TestParsePairs(t *testing.T) {
	got, err := ParsePairs([]byte("\ufeffTag;Value;Unit\r\nT1;180,5;°C\r\n\r\nPROG;A,B\r\n"))
	if err != nil || len(got) != 2 || got[0] != (Pair{"T1", "180.5"}) || got[1] != (Pair{"PROG", "A,B"}) {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", "T1", "T1,1\nt1,2", "tag,value", "T1,\"x"} {
		if got, err := ParsePairs([]byte(bad)); err == nil {
			t.Errorf("%q was read as %v", bad, got)
		}
	}
}

func TestMedian(t *testing.T) {
	var tally Tally
	if tally.Median() != 0 || tally.FirstRate() != 0 {
		t.Error("an empty tally must give zero")
	}
	tally.times = []time.Duration{9, 1, 4, 2}
	if tally.Median() != 3 {
		t.Errorf("median %v", tally.Median())
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, address string) (*Service, int64) {
	t.Helper()
	db, err := store.Open(t.TempDir())
	must(t, err)
	s := New(db, audit.New(db))
	must(t, db.Load())
	t.Cleanup(func() { db.Close() })
	typeID, err := s.SaveType("eng", MachineType{Code: "OVEN"})
	must(t, err)
	for _, p := range []Param{
		{Tag: "TEMP", Name: "Temperature", Kind: Number, Min: 20, Max: 250, Decimals: 1, Tolerance: 0.2, Critical: true, HasRegister: true, Register: 100, Encoding: Float32, Factor: 1},
		{Tag: "BELT", Name: "Belt speed", Kind: Number, Min: 0, Max: 10, Decimals: 2, HasRegister: true, Register: 102, Encoding: Uint16, Factor: 100},
		{Tag: "FAN", Name: "Fan", Kind: Switch, HasRegister: true, Register: 103},
	} {
		p.TypeID = typeID
		_, err := s.SaveParam("eng", p)
		must(t, err)
	}
	machine, err := s.SaveMachine("eng", Machine{Code: "OVEN-1", TypeID: typeID, Method: ByModbus, Address: address, HasReady: true, ReadyRegister: 1})
	must(t, err)
	product, err := s.SaveProduct("eng", Product{Code: "P1"})
	must(t, err)
	recipe, err := s.AddRecipe("eng", product, machine)
	must(t, err)
	version, err := s.AddVersion("eng", recipe, 0)
	must(t, err)
	must(t, s.SaveValues("eng", version, "first", map[int64]string{1: "180.1", 2: "1.25", 3: "on"}))
	must(t, s.Submit("eng", version))
	if err := s.Approve("eng", version, ""); err == nil {
		t.Fatal("the author must not approve")
	}
	must(t, s.Approve("boss", version, ""))
	order, err := s.SaveOrder("eng", Order{Number: "W1", ProductID: product, MachineID: machine, Quantity: 10, Due: time.Now(), Priority: 5})
	must(t, err)
	return s, order
}

func send(t *testing.T, s *Service) DownloadView {
	t.Helper()
	id, err := s.Request("op", 1, "w1")
	must(t, err)
	must(t, s.Transmit("op", id))
	v, err := s.Download(id)
	must(t, err)
	return v
}

func TestModbusDownload(t *testing.T) {
	plc := &controller{registers: map[uint16]uint16{}, broken: map[uint16]bool{}}
	s, order := setup(t, plc.serve(t))

	// The machine is not ready: nothing is written and nothing is uncertain.
	v := send(t, s)
	if v.Download.Status != Failed || v.Download.Touched || !strings.Contains(v.Download.Message, "not ready") || len(plc.registers) != 0 {
		t.Fatalf("not ready: %+v", v.Download)
	}

	plc.registers[1] = 1
	v = send(t, s)
	if v.Download.Status != Verified || plc.registers[102] != 125 || plc.registers[103] != 1 {
		t.Fatalf("good download: %+v %v", v.Download, plc.registers)
	}

	// Somebody turns a knob before the start.
	plc.Lock()
	plc.registers[102] = 130
	plc.Unlock()
	k, err := s.ReadBack("op", 1)
	must(t, err)
	if k.Different != 1 || k.Detail != "BELT is 1.3 instead of 1.25" {
		t.Fatalf("check: %+v", k)
	}
	if err := s.StartOrder("op", order); err == nil {
		t.Fatal("started with changed settings")
	}
	send(t, s)
	must(t, s.StartOrder("op", order))

	// The controller confirms a critical value but does not keep it.
	plc.Lock()
	plc.broken[100], plc.broken[101] = true, true
	plc.registers[100] = 0
	plc.Unlock()
	v = send(t, s)
	if v.Download.Status != Mismatch || v.CanTake {
		t.Fatalf("lost critical value: %+v", v.Download)
	}
	if err := s.Accept("eng", v.Download.ID, "no harm"); err == nil {
		t.Fatal("a critical difference was accepted")
	}

	plc.Lock()
	plc.refuse = true
	plc.Unlock()
	v = send(t, s)
	if v.Download.Status != Failed || !v.Download.Touched || !strings.Contains(v.Download.Message, "register does not exist") {
		t.Fatalf("refused: %+v", v.Download)
	}
	st, err := s.Station(1)
	must(t, err)
	if st.Load.State != LoadUnknown || st.Outdated == "" {
		t.Fatalf("station: %+v %q", st.Load.State, st.Outdated)
	}

	r, err := s.Report(time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	must(t, err)
	if r.Requested != 5 || r.Ended != 5 || r.FirstTime != 2 || r.Mismatches != 1 || r.Failures != 2 || r.FirstRate() != 40 {
		t.Fatalf("report: %+v", r.Tally)
	}
}

func TestGatewayLimits(t *testing.T) {
	s, _ := setup(t, "127.0.0.1:1")
	must(t, func() error {
		_, err := s.SaveMachine("eng", Machine{Meta: store.Meta{ID: 1}, Code: "OVEN-1", TypeID: 1, Method: ByGateway, Active: true})
		return err
	}())
	id, err := s.Request("op", 1, "W1")
	must(t, err)
	must(t, s.Expire(time.Now().Add(3*time.Minute)))
	v, err := s.Download(id)
	must(t, err)
	if v.Download.Status != Expired || v.Download.Touched {
		t.Fatalf("never fetched: %+v", v.Download)
	}
	if _, err = s.Request("op", 1, "W1"); err != nil {
		t.Fatal(err)
	}
	taken, err := s.Take("gw", 1)
	must(t, err)
	must(t, s.Expire(time.Now().Add(6*time.Minute)))
	v, err = s.Download(taken.Download.ID)
	must(t, err)
	if v.Download.Status != Expired || !v.Download.Touched {
		t.Fatalf("never answered: %+v", v.Download)
	}
	if err := s.Result("gw", taken.Download.ID, map[string]string{"TEMP": "180.1"}); err == nil {
		t.Fatal("a late answer was taken")
	}
}
