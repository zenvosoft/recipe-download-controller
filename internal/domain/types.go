// Package domain holds the recipe records, the rules for sending settings to a
// machine and the calculations.
package domain

import (
	"math"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/recipe-download-controller/internal/platform/store"
)

// How settings get into a machine.
const (
	ByGateway = "gateway" // a program near the machine fetches them through the API
	ByModbus  = "modbus"  // this program writes holding registers over Modbus TCP
	ByHand    = "manual"  // the operator types them at the control
)

// Kinds of parameters.
const (
	Number = "number"
	Switch = "switch"
	Text   = "text"
)

// States of a recipe version.
const (
	Draft      = "draft"
	Submitted  = "submitted"
	Approved   = "approved"
	Superseded = "superseded"
	Rejected   = "rejected"
	Withdrawn  = "withdrawn"
)

// States of an order.
const (
	OrderOpen      = "open"
	OrderRunning   = "running"
	OrderFinished  = "finished"
	OrderCancelled = "cancelled"
)

// States of a download.
const (
	Queued    = "queued"    // waits for the gateway
	Sending   = "sending"   // values are on their way or being typed
	Verified  = "verified"  // read back without a difference
	Accepted  = "accepted"  // differences on uncritical parameters accepted by an engineer
	Mismatch  = "mismatch"  // read back with a difference
	Failed    = "failed"    // could not be written or read
	Expired   = "expired"   // nobody answered in time
	Cancelled = "cancelled" // stopped by a person
)

// States of a compared value.
const (
	NotRead = ""
	Same    = "same"
	Differs = "differs"
	Missing = "missing" // a critical value that was not read back
)

// Settings are the time limits for gateways.
type Settings struct {
	store.Meta
	PickupMinutes int64 `json:"pickup_minutes"`
	ResultMinutes int64 `json:"result_minutes"`
}

func defaults() Settings { return Settings{PickupMinutes: 2, ResultMinutes: 5} }

// MachineType owns the list of parameters that its machines need.
type MachineType struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// Label is the code with the name.
func (t MachineType) Label() string { return label(t.Code, t.Name) }

// Param is one setting of a machine type.
type Param struct {
	store.Meta
	TypeID      int64   `json:"type_id"`
	Position    int64   `json:"position"`
	Tag         string  `json:"tag"`
	Name        string  `json:"name"`
	Group       string  `json:"group"`
	Unit        string  `json:"unit"`
	Kind        string  `json:"kind"`
	Decimals    int64   `json:"decimals"`
	Min         float64 `json:"min"`
	Max         float64 `json:"max"`
	Tolerance   float64 `json:"tolerance"`
	Critical    bool    `json:"critical"`
	HasRegister bool    `json:"has_register"`
	Register    int64   `json:"register"`
	Encoding    string  `json:"encoding"`
	Factor      float64 `json:"factor"`
	Active      bool    `json:"active"`
}

// Limits describes the permitted values.
func (p Param) Limits() string {
	switch p.Kind {
	case Switch:
		return "on or off"
	case Text:
		return "text"
	}
	return trim(p.Min) + " to " + trim(p.Max)
}

// Step is the smallest change of a number field.
func (p Param) Step() string { return trim(math.Pow(10, -float64(p.Decimals))) }

// Machine receives settings.
type Machine struct {
	store.Meta
	Code          string `json:"code"`
	Name          string `json:"name"`
	TypeID        int64  `json:"type_id"`
	Method        string `json:"method"`
	Address       string `json:"address"` // host:port for Modbus TCP
	Unit          int64  `json:"unit"`
	LowWordFirst  bool   `json:"low_word_first"`
	HasReady      bool   `json:"has_ready"`
	ReadyRegister int64  `json:"ready_register"`
	Active        bool   `json:"active"`
}

// Label is the code with the name.
func (m Machine) Label() string { return label(m.Code, m.Name) }

// MethodText names the way of sending.
func (m Machine) MethodText() string { return MethodText(m.Method) }

// MethodText names a way of sending.
func MethodText(method string) string {
	switch method {
	case ByGateway:
		return "Gateway through the API"
	case ByModbus:
		return "Modbus TCP"
	}
	return "Typed at the control"
}

// Product is what an order makes.
type Product struct {
	store.Meta
	Code   string `json:"code"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// Label is the code with the name.
func (p Product) Label() string { return label(p.Code, p.Name) }

// Recipe joins a product and a machine.
type Recipe struct {
	store.Meta
	ProductID int64 `json:"product_id"`
	MachineID int64 `json:"machine_id"`
}

// Version is a numbered set of values.
type Version struct {
	store.Meta
	RecipeID     int64     `json:"recipe_id"`
	No           int64     `json:"no"`
	Status       string    `json:"status"`
	Note         string    `json:"note"`
	CreatedBy    string    `json:"created_by"`
	Editors      []string  `json:"editors"`
	SubmittedBy  string    `json:"submitted_by"`
	SubmittedAt  time.Time `json:"submitted_at"`
	DecidedBy    string    `json:"decided_by"`
	DecidedAt    time.Time `json:"decided_at"`
	DecisionNote string    `json:"decision_note"`
	EndNote      string    `json:"end_note"`
}

// StatusText is the state in words.
func (v Version) StatusText() string { return title(v.Status) }

// Wrote reports whether the person made, changed or submitted the version.
func (v Version) Wrote(actor string) bool {
	if v.CreatedBy == actor || v.SubmittedBy == actor {
		return true
	}
	for _, e := range v.Editors {
		if e == actor {
			return true
		}
	}
	return false
}

// Open reports whether the version still needs a decision.
func (v Version) Open() bool { return v.Status == Draft || v.Status == Submitted }

// Value is one setting in a version.
type Value struct {
	store.Meta
	VersionID int64  `json:"version_id"`
	ParamID   int64  `json:"param_id"`
	Value     string `json:"value"`
}

// Order is one job on one machine.
type Order struct {
	store.Meta
	Number     string    `json:"number"`
	ProductID  int64     `json:"product_id"`
	MachineID  int64     `json:"machine_id"`
	Quantity   int64     `json:"quantity"`
	Done       int64     `json:"done"`
	Due        time.Time `json:"due"`
	Priority   int64     `json:"priority"` // 1 first, 9 last
	Status     string    `json:"status"`
	Note       string    `json:"note"`
	StartedBy  string    `json:"started_by"`
	StartedAt  time.Time `json:"started_at"`
	EndedAt    time.Time `json:"ended_at"`
	AdjustedAt time.Time `json:"adjusted_at"` // last temporary change
}

// StatusText is the state in words.
func (o Order) StatusText() string { return title(o.Status) }

// Closed reports whether nothing more happens to the order.
func (o Order) Closed() bool { return o.Status == OrderFinished || o.Status == OrderCancelled }

// Adjustment is a temporary value for one order only.
type Adjustment struct {
	store.Meta
	OrderID int64  `json:"order_id"`
	ParamID int64  `json:"param_id"`
	Value   string `json:"value"`
	Reason  string `json:"reason"`
	By      string `json:"by"`
	Removed bool   `json:"removed"`
}

// Download is one transfer of settings to a machine.
type Download struct {
	store.Meta
	MachineID   int64     `json:"machine_id"`
	OrderID     int64     `json:"order_id"`
	VersionID   int64     `json:"version_id"`
	Method      string    `json:"method"`
	Status      string    `json:"status"`
	Touched     bool      `json:"touched"` // values may have reached the machine
	RequestedBy string    `json:"requested_by"`
	TakenAt     time.Time `json:"taken_at"`
	EndedAt     time.Time `json:"ended_at"`
	ResultBy    string    `json:"result_by"`
	FirstResult string    `json:"first_result"`
	Results     int64     `json:"results"`
	Message     string    `json:"message"`
}

// StatusText is the state in words.
func (d Download) StatusText() string {
	switch d.Status {
	case Queued:
		return "Waiting for the gateway"
	case Sending:
		if d.Method == ByHand {
			return "Being typed"
		}
		return "Being sent"
	case Accepted:
		return "Accepted with differences"
	case Mismatch:
		return "Values differ"
	case Expired:
		return "No answer in time"
	}
	return title(d.Status)
}

// Open reports whether the transfer is still going on.
func (d Download) Open() bool { return d.Status == Queued || d.Status == Sending }

// Good reports whether the machine was seen with the right settings.
func (d Download) Good() bool { return d.Status == Verified || d.Status == Accepted }

// Took is the time from the request to the end.
func (d Download) Took() time.Duration {
	if d.EndedAt.IsZero() {
		return 0
	}
	return d.EndedAt.Sub(d.CreatedAt)
}

// Line is one value of a download, copied so that later changes to recipes and
// parameters do not alter what was sent.
type Line struct {
	store.Meta
	DownloadID int64     `json:"download_id"`
	ParamID    int64     `json:"param_id"`
	Position   int64     `json:"position"`
	Tag        string    `json:"tag"`
	Name       string    `json:"name"`
	Group      string    `json:"group"`
	Unit       string    `json:"unit"`
	Kind       string    `json:"kind"`
	Decimals   int64     `json:"decimals"`
	Tolerance  float64   `json:"tolerance"`
	Critical   bool      `json:"critical"`
	Target     string    `json:"target"`
	Adjusted   bool      `json:"adjusted"` // temporary value of the order
	Actual     string    `json:"actual"`   // last value read back
	State      string    `json:"state"`
	ReadAt     time.Time `json:"read_at"`
	Diffs      int64     `json:"diffs"` // how often a difference was seen
}

// Show prints a value for people.
func (l Line) Show(v string) string { return show(l.Kind, v) }

// TargetText is the wanted value for people.
func (l Line) TargetText() string { return show(l.Kind, l.Target) }

// ActualText is the value read back for people.
func (l Line) ActualText() string { return show(l.Kind, l.Actual) }

// Bad reports whether the line stands in the way of production.
func (l Line) Bad() bool { return l.State == Differs || l.State == Missing }

// Check is a later comparison of the machine with its download.
type Check struct {
	store.Meta
	MachineID  int64  `json:"machine_id"`
	DownloadID int64  `json:"download_id"`
	Source     string `json:"source"`
	By         string `json:"by"`
	Compared   int64  `json:"compared"`
	Different  int64  `json:"different"`
	Detail     string `json:"detail"`
}

// Refusal is an attempt that the rules stopped.
type Refusal struct {
	store.Meta
	MachineID int64  `json:"machine_id"`
	OrderID   int64  `json:"order_id"`
	Kind      string `json:"kind"`
	Reason    string `json:"reason"`
	Scan      string `json:"scan"`
	By        string `json:"by"`
}

// Reasons for a refusal, used in the report.
const (
	WhyOrder   = "order"
	WhyMachine = "machine"
	WhyRecipe  = "recipe"
	WhyLimits  = "limits"
	WhyBusy    = "busy"
	WhySetup   = "setup"
)

// KindText names the group of a refusal.
func KindText(kind string) string {
	switch kind {
	case WhyOrder:
		return "Order unknown or not open"
	case WhyMachine:
		return "Order of another machine"
	case WhyRecipe:
		return "No approved recipe"
	case WhyLimits:
		return "Value outside the limits"
	case WhyBusy:
		return "Machine busy"
	}
	return "Machine or parameter not set up"
}

func label(code, name string) string {
	if name == "" {
		return code
	}
	return code + " " + name
}

func title(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

func trim(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func show(kind, v string) string {
	if kind == Switch {
		switch v {
		case "1":
			return "on"
		case "0":
			return "off"
		}
	}
	return v
}

// round cuts a number to the decimals of a parameter.
func round(v float64, decimals int64) float64 {
	k := math.Pow(10, float64(decimals))
	if r := math.Round(v*k) / k; !math.IsInf(r, 0) && !math.IsNaN(r) {
		return r
	}
	return v
}
