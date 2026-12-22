package domain

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/recipe-download-controller/internal/platform/audit"
	"zenvosoft.com/recipe-download-controller/internal/platform/fault"
	"zenvosoft.com/recipe-download-controller/internal/platform/store"
)

// What is known about the settings in a machine.
const (
	LoadNone    = "none"    // nothing was sent yet
	LoadGood    = "good"    // the last download was read back
	LoadUnknown = "unknown" // the last download did not end well
	LoadChanged = "changed" // a later check found a difference
)

// Load is what a machine has, as far as this program knows.
type Load struct {
	State    string
	Download Download // the last one that may have reached the machine
	Order    Order
	Version  Version
	Lines    []Line
	Open     Download // a transfer that is going on, ID zero when none
}

// Text is the state in words.
func (l Load) Text() string {
	switch l.State {
	case LoadGood:
		if l.Download.Status == Accepted {
			return l.Download.StatusText()
		}
		return "Settings read back"
	case LoadUnknown:
		return "Settings uncertain"
	case LoadChanged:
		return "Changed at the machine"
	}
	return "Nothing sent yet"
}

func (s *Service) openDownload(tx *store.Tx, machineID int64) (Download, bool) {
	return s.downloads.First(tx, func(d Download) bool { return d.MachineID == machineID && d.Open() })
}

func (s *Service) downloadLines(tx *store.Tx, id int64) []Line {
	out := s.lines.List(tx, func(l Line) bool { return l.DownloadID == id })
	slices.SortStableFunc(out, func(a, b Line) int { return cmp.Compare(a.Position, b.Position) })
	return out
}

func (s *Service) load(tx *store.Tx, m Machine) (Load, error) {
	l := Load{State: LoadNone}
	l.Open, _ = s.openDownload(tx, m.ID)
	for _, d := range s.downloads.List(tx, func(d Download) bool { return d.MachineID == m.ID && d.Touched }) {
		l.Download = d
	}
	if l.Download.ID == 0 {
		return l, nil
	}
	var err error
	if l.Order, err = s.orders.Get(tx, l.Download.OrderID); err != nil {
		return l, err
	}
	if l.Version, err = s.versions.Get(tx, l.Download.VersionID); err != nil {
		return l, err
	}
	l.Lines = s.downloadLines(tx, l.Download.ID)
	l.State = LoadUnknown
	if l.Download.Good() {
		l.State = LoadGood
		if l.Download.Status == Verified && slices.ContainsFunc(l.Lines, Line.Bad) {
			l.State = LoadChanged
		}
		// Accepted differences are uncritical, so only a critical one counts.
		if l.Download.Status == Accepted && slices.ContainsFunc(l.Lines, func(x Line) bool { return x.Critical && x.Bad() }) {
			l.State = LoadChanged
		}
	}
	return l, nil
}

// block is a reason not to send.
type block struct{ Kind, Text string }

type planned struct {
	version Version
	lines   []Line
}

// plan works out what an order needs on a machine, or why nothing may be sent.
func (s *Service) plan(tx *store.Tx, m Machine, o Order) (planned, block, error) {
	var out planned
	stop := func(kind, text string, args ...any) (planned, block, error) {
		return out, block{kind, fmt.Sprintf(text, args...)}, nil
	}
	if o.Closed() {
		return stop(WhyOrder, "Order %s is %s.", o.Number, o.Status)
	}
	if o.MachineID != m.ID {
		right, err := s.machines.Get(tx, o.MachineID)
		if err != nil {
			return out, block{}, err
		}
		return stop(WhyMachine, "Order %s is planned on %s, not on %s.", o.Number, right.Code, m.Code)
	}
	if !m.Active {
		return stop(WhySetup, "Machine %s is not in use.", m.Code)
	}
	p, err := s.products.Get(tx, o.ProductID)
	if err != nil {
		return out, block{}, err
	}
	r, ok := s.recipe(tx, o.ProductID, m.ID)
	if ok {
		out.version, ok = s.versionIn(tx, r.ID, Approved)
	}
	if !ok {
		return stop(WhyRecipe, "There is no approved recipe for %s on %s.", p.Code, m.Code)
	}
	vals := s.valueMap(tx, out.version.ID)
	adjusted := map[int64]string{}
	for _, a := range s.activeAdjustments(tx, o.ID) {
		adjusted[a.ParamID] = a.Value
	}
	for _, x := range s.activeParams(tx, m.TypeID) {
		raw, temp := adjusted[x.ID]
		if !temp {
			raw = vals[x.ID]
		}
		val, problem := x.Clean(raw)
		if problem != "" {
			return stop(WhyLimits, "Recipe version %d does not fit: %s Make a new version.", out.version.No, problem)
		}
		if m.Method == ByModbus && !x.HasRegister {
			return stop(WhySetup, "%s has no register, so it cannot be sent over Modbus.", x.Tag)
		}
		out.lines = append(out.lines, Line{ParamID: x.ID, Position: x.Position, Tag: x.Tag, Name: x.Name, Group: x.Group, Unit: x.Unit, Kind: x.Kind,
			Decimals: x.Decimals, Tolerance: x.Tolerance, Critical: x.Critical, Target: val, Adjusted: temp})
	}
	if other, busy := s.running(tx, m.ID); busy && other.ID != o.ID {
		return stop(WhyBusy, "Order %s is running on %s. Finish or interrupt it first.", other.Number, m.Code)
	}
	if d, open := s.openDownload(tx, m.ID); open {
		return stop(WhyBusy, "Download %d to %s is still going on.", d.ID, m.Code)
	}
	return out, block{}, nil
}

// Request starts a download for the order whose number was scanned at the
// machine. A refusal is recorded, because the report shows why people were
// stopped.
func (s *Service) Request(actor string, machineID int64, scan string) (int64, error) {
	scan = strings.TrimSpace(scan)
	if scan == "" {
		return 0, fault.Invalid("order", "Scan or type the order number.")
	}
	var id int64
	var refused error
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, machineID)
		if err != nil {
			return err
		}
		o, found := s.orders.First(tx, func(o Order) bool { return same(o.Number, scan) })
		why := block{WhyOrder, fmt.Sprintf("There is no order %q.", scan)}
		var p planned
		if found {
			if p, why, err = s.plan(tx, m, o); err != nil {
				return err
			}
		}
		if why.Text != "" {
			refused = fault.Invalid("", "%s", why.Text)
			if err := s.refusals.Insert(tx, &Refusal{MachineID: m.ID, OrderID: o.ID, Kind: why.Kind, Reason: why.Text, Scan: scan, By: actor}); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "refused download", "machine", m.ID, why.Text)
		}
		d := Download{MachineID: m.ID, OrderID: o.ID, VersionID: p.version.ID, Method: m.Method, Status: Queued, RequestedBy: actor}
		if m.Method != ByGateway {
			d.Status, d.TakenAt = Sending, time.Now().UTC()
		}
		d.Touched = m.Method == ByHand // the operator starts to type at once
		if err := s.downloads.Insert(tx, &d); err != nil {
			return err
		}
		id = d.ID
		for _, l := range p.lines {
			l.DownloadID = id
			if err := s.lines.Insert(tx, &l); err != nil {
				return err
			}
		}
		return s.log.Add(tx, actor, "requested", "download", id, fmt.Sprintf("order %s, recipe version %d to %s", o.Number, p.version.No, m.Code))
	})
	if err == nil {
		err = refused
	}
	return id, err
}

// cells joins the lines of a download with their registers.
func (s *Service) cells(tx *store.Tx, lines []Line) ([]cell, error) {
	out := make([]cell, 0, len(lines))
	for _, l := range lines {
		p, err := s.params.Get(tx, l.ParamID)
		if err != nil {
			return nil, err
		}
		if !p.HasRegister {
			return nil, fault.Invalid("", "%s has no register.", l.Tag)
		}
		v, _ := number(l.Target)
		out = append(out, cell{l.Tag, uint16(p.Register), p.Encoding, p.Factor, v})
	}
	return out, nil
}

// Transmit writes a download over Modbus TCP and reads it back. The network is
// used outside of any transaction, so a slow machine does not stop the others.
func (s *Service) Transmit(actor string, id int64) error {
	var m Machine
	var cells []cell
	err := s.db.View(func(tx *store.Tx) error {
		d, err := s.downloads.Get(tx, id)
		if err != nil {
			return err
		}
		if d.Method != ByModbus || d.Status != Sending {
			return fault.Invalid("", "This download is not waiting for Modbus.")
		}
		if m, err = s.machines.Get(tx, d.MachineID); err != nil {
			return err
		}
		cells, err = s.cells(tx, s.downloadLines(tx, id))
		return err
	})
	if err != nil {
		return err
	}
	touched, err := writeCells(m, cells)
	if err != nil {
		return s.Fail(actor, id, err.Error(), touched)
	}
	actuals, err := readCells(m, cells)
	if err != nil {
		return s.Fail(actor, id, "values were written but not read back: "+err.Error(), true)
	}
	return s.Result(actor, id, actuals)
}

// Recover closes Modbus transfers that a stop of this program interrupted.
func (s *Service) Recover() error {
	return s.db.Update(func(tx *store.Tx) error {
		for _, d := range s.downloads.List(tx, func(d Download) bool { return d.Method == ByModbus && d.Status == Sending }) {
			if err := s.end(tx, "system", &d, Failed, "the program stopped during the transfer", true); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) end(tx *store.Tx, actor string, d *Download, status, message string, touched bool) error {
	d.Status, d.Message, d.EndedAt, d.ResultBy = status, message, time.Now().UTC(), actor
	d.Touched = d.Touched || touched
	if d.FirstResult == "" && status != Cancelled {
		d.FirstResult = status
	}
	if err := s.downloads.Update(tx, d); err != nil {
		return err
	}
	return s.log.Add(tx, actor, status, "download", d.ID, message)
}

// Fail ends a download that could not be written or read back.
func (s *Service) Fail(actor string, id int64, message string, touched bool) error {
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.downloads.Get(tx, id)
		if err != nil {
			return err
		}
		if d.Status != Sending {
			return fault.Invalid("", "Download %d is not being sent.", id)
		}
		return s.end(tx, actor, &d, Failed, message, touched)
	})
}

// CancelDownload stops a transfer. If values may have reached the machine, its
// settings count as uncertain from now on.
func (s *Service) CancelDownload(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.downloads.Get(tx, id)
		if err != nil {
			return err
		}
		if !d.Open() || (d.Method == ByModbus && d.Status == Sending) {
			return fault.Invalid("", "This download cannot be cancelled any more.")
		}
		return s.end(tx, actor, &d, Cancelled, "", false)
	})
}

// Expire ends downloads that a gateway did not fetch or answer in time.
// Downloads typed by hand have no limit.
func (s *Service) Expire(now time.Time) error {
	late := func(tx *store.Tx) []Download {
		l := s.limits(tx)
		return s.downloads.List(tx, func(d Download) bool {
			return d.Method == ByGateway && (d.Status == Queued && now.Sub(d.CreatedAt) > time.Duration(l.PickupMinutes)*time.Minute ||
				d.Status == Sending && now.Sub(d.TakenAt) > time.Duration(l.ResultMinutes)*time.Minute)
		})
	}
	var any bool
	if err := s.db.View(func(tx *store.Tx) error { any = len(late(tx)) > 0; return nil }); err != nil || !any {
		return err
	}
	return s.db.Update(func(tx *store.Tx) error {
		for _, d := range late(tx) {
			message := "no gateway fetched the settings, the machine was not changed"
			if d.Status == Sending {
				message = "the gateway fetched the settings and never reported a result"
			}
			if err := s.end(tx, "system", &d, Expired, message, d.Status == Sending); err != nil {
				return err
			}
		}
		return nil
	})
}

// Take hands the waiting download of a machine to its gateway. ID zero means
// that nothing waits.
func (s *Service) Take(actor string, machineID int64) (DownloadView, error) {
	if err := s.Expire(time.Now()); err != nil {
		return DownloadView{}, err
	}
	var id int64
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, machineID)
		if err != nil {
			return err
		}
		if m.Method != ByGateway {
			return fault.Invalid("", "Machine %s does not use a gateway.", m.Code)
		}
		d, ok := s.downloads.First(tx, func(d Download) bool { return d.MachineID == machineID && d.Status == Queued })
		if !ok {
			return nil
		}
		id = d.ID
		d.Status, d.TakenAt, d.Touched = Sending, time.Now().UTC(), true
		if err := s.downloads.Update(tx, &d); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "fetched", "download", id, "by the gateway")
	})
	if err != nil || id == 0 {
		return DownloadView{}, err
	}
	return s.Download(id)
}

// compare writes the values read from the machine into the lines. A tag that
// is not in the download is an error, because it points to a wrong list.
func (s *Service) compare(tx *store.Tx, lines []Line, actuals map[string]string) (compared, different int64, detail []string, err error) {
	now := time.Now().UTC()
	known := map[string]bool{}
	for i := range lines {
		l := &lines[i]
		for tag, raw := range actuals {
			if !same(tag, l.Tag) {
				continue
			}
			known[tag] = true
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if l.Actual, err = l.readActual(raw); err != nil {
				return 0, 0, nil, err
			}
			compared++
			l.ReadAt, l.State = now, Same
			if !l.matches(l.Actual) {
				l.State = Differs
				l.Diffs++
				different++
				detail = append(detail, fmt.Sprintf("%s is %s instead of %s", l.Tag, l.ActualText(), l.TargetText()))
			}
		}
	}
	for tag := range actuals {
		if !known[tag] {
			return 0, 0, nil, fault.Invalid("", "The download has no tag %q.", tag)
		}
	}
	if compared == 0 {
		return 0, 0, nil, fault.Invalid("", "No values were read back.")
	}
	return compared, different, detail, nil
}

func (s *Service) saveLines(tx *store.Tx, lines []Line) error {
	for i := range lines {
		if err := s.lines.Update(tx, &lines[i]); err != nil {
			return err
		}
	}
	return nil
}

// Result compares the values read back with the values sent. Every critical
// value must be there. After a difference the result can be sent again, for
// example when the operator has corrected a typing error.
func (s *Service) Result(actor string, id int64, actuals map[string]string) error {
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.downloads.Get(tx, id)
		if err != nil {
			return err
		}
		if d.Status != Sending && d.Status != Mismatch {
			return fault.Invalid("", "Download %d is %s and takes no result.", id, strings.ToLower(d.StatusText()))
		}
		if s.downloads.Count(tx, func(x Download) bool { return x.MachineID == d.MachineID && x.ID > id && (x.Touched || x.Open()) }) > 0 {
			return fault.Invalid("", "There is a newer download to this machine.")
		}
		lines := s.downloadLines(tx, id)
		if _, _, _, err := s.compare(tx, lines, actuals); err != nil {
			return err
		}
		var wrong []string
		for i := range lines {
			l := &lines[i]
			if l.State == NotRead && l.Critical {
				l.State = Missing
			}
			switch l.State {
			case Differs:
				wrong = append(wrong, fmt.Sprintf("%s is %s instead of %s", l.Tag, l.ActualText(), l.TargetText()))
			case Missing:
				wrong = append(wrong, l.Tag+" was not read back")
			}
		}
		if err := s.saveLines(tx, lines); err != nil {
			return err
		}
		d.Results++
		if len(wrong) > 0 {
			return s.end(tx, actor, &d, Mismatch, strings.Join(wrong, ", "), true)
		}
		return s.end(tx, actor, &d, Verified, "", true)
	})
}

// Accept lets production go on although uncritical values differ.
func (s *Service) Accept(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write why the difference is acceptable.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		d, err := s.downloads.Get(tx, id)
		if err != nil {
			return err
		}
		if d.Status != Mismatch {
			return fault.Invalid("", "Only a download with differences can be accepted.")
		}
		for _, l := range s.downloadLines(tx, id) {
			if l.Critical && l.Bad() {
				return fault.Invalid("", "%s is critical, so the difference cannot be accepted. Correct it at the machine.", l.Tag)
			}
		}
		return s.end(tx, actor, &d, Accepted, note, true)
	})
}

// CheckMachine compares values read later with the last good download.
func (s *Service) CheckMachine(actor, source string, machineID int64, actuals map[string]string) (Check, error) {
	var c Check
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, machineID)
		if err != nil {
			return err
		}
		l, err := s.load(tx, m)
		if err != nil {
			return err
		}
		if l.Open.ID != 0 {
			return fault.Invalid("", "A download to %s is going on. Check after it has ended.", m.Code)
		}
		if l.State != LoadGood && l.State != LoadChanged {
			return fault.Invalid("", "There is no finished download on %s to compare with.", m.Code)
		}
		n, bad, detail, err := s.compare(tx, l.Lines, actuals)
		if err != nil {
			return err
		}
		if err := s.saveLines(tx, l.Lines); err != nil {
			return err
		}
		c = Check{MachineID: m.ID, DownloadID: l.Download.ID, Source: source, By: actor, Compared: n, Different: bad, Detail: strings.Join(detail, ", ")}
		if err := s.checks.Insert(tx, &c); err != nil {
			return err
		}
		if bad == 0 {
			return s.log.Add(tx, actor, "checked", "machine", m.ID, fmt.Sprintf("%d values, no difference", n))
		}
		return s.log.Add(tx, actor, "found differences", "machine", m.ID, c.Detail)
	})
	return c, err
}

// ReadBack reads the present values over Modbus and compares them.
func (s *Service) ReadBack(actor string, machineID int64) (Check, error) {
	var m Machine
	var cells []cell
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if m, err = s.machines.Get(tx, machineID); err != nil {
			return err
		}
		if m.Method != ByModbus {
			return fault.Invalid("", "Machine %s is not connected over Modbus.", m.Code)
		}
		l, err := s.load(tx, m)
		if err != nil {
			return err
		}
		if len(l.Lines) == 0 {
			return fault.Invalid("", "Nothing was sent to %s yet.", m.Code)
		}
		cells, err = s.cells(tx, l.Lines)
		return err
	})
	if err != nil {
		return Check{}, err
	}
	actuals, err := readCells(m, cells)
	if err != nil {
		return Check{}, fault.Invalid("", "%s could not be read: %v.", m.Code, err)
	}
	return s.CheckMachine(actor, "modbus", machineID, actuals)
}

// DownloadView is everything on the page of a download.
type DownloadView struct {
	Download Download
	Machine  Machine
	Order    Order
	Product  Product
	Version  Version
	Lines    []Line
	Latest   bool // no newer download reached the machine
	CanTake  bool // an engineer may accept the differences
	Checks   []Check
	History  []audit.Entry
}

// Differences counts the values that differ now.
func (v DownloadView) Differences() int {
	n := 0
	for _, l := range v.Lines {
		if l.Bad() {
			n++
		}
	}
	return n
}

// Download loads the page of a download.
func (s *Service) Download(id int64) (DownloadView, error) {
	var v DownloadView
	err := s.db.View(func(tx *store.Tx) error {
		row, err := s.downloadRow(tx, id)
		if err != nil {
			return err
		}
		v.Download, v.Machine, v.Order, v.Product, v.Version = row.Download, row.Machine, row.Order, row.Product, row.Version
		v.Lines = s.downloadLines(tx, id)
		v.Latest = s.downloads.Count(tx, func(d Download) bool {
			return d.MachineID == v.Machine.ID && d.ID > id && (d.Touched || d.Open())
		}) == 0
		v.CanTake = v.Download.Status == Mismatch && v.Latest && !slices.ContainsFunc(v.Lines, func(l Line) bool { return l.Critical && l.Bad() })
		v.Checks = s.checks.List(tx, func(c Check) bool { return c.DownloadID == id })
		slices.Reverse(v.Checks)
		v.History = s.log.For(tx, "download", id)
		return nil
	})
	return v, err
}

// DownloadRow is a download in a list.
type DownloadRow struct {
	Download Download
	Machine  Machine
	Order    Order
	Product  Product
	Version  Version
}

func (s *Service) downloadRow(tx *store.Tx, id int64) (r DownloadRow, err error) {
	if r.Download, err = s.downloads.Get(tx, id); err != nil {
		return r, err
	}
	if r.Machine, err = s.machines.Get(tx, r.Download.MachineID); err != nil {
		return r, err
	}
	if r.Order, err = s.orders.Get(tx, r.Download.OrderID); err != nil {
		return r, err
	}
	if r.Product, err = s.products.Get(tx, r.Order.ProductID); err != nil {
		return r, err
	}
	r.Version, err = s.versions.Get(tx, r.Download.VersionID)
	return r, err
}

// DownloadFilter selects downloads. From is included, To is not.
type DownloadFilter struct {
	From, To  time.Time
	MachineID int64
	Status    string
	Search    string
}

// Downloads lists downloads, newest first.
func (s *Service) Downloads(f DownloadFilter) ([]DownloadRow, error) {
	search := strings.ToLower(f.Search)
	var out []DownloadRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, d := range s.downloads.List(tx, func(d Download) bool {
			return !d.CreatedAt.Before(f.From) && d.CreatedAt.Before(f.To) && (f.MachineID == 0 || d.MachineID == f.MachineID) && (f.Status == "" || d.Status == f.Status)
		}) {
			row, err := s.downloadRow(tx, d.ID)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(row.Order.Number+" "+row.Product.Label()), search) {
				out = append(out, row)
			}
		}
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// Station is the page that an operator uses at a machine.
type Station struct {
	Machine  Machine
	Type     MachineType
	Load     Load
	Running  OrderRow // ID zero when none
	Next     []OrderRow
	Checks   []Check
	Refusals []Refusal
	History  []audit.Entry
	Outdated string // why the running order should get new settings
}

// Station loads the page of a machine.
func (s *Service) Station(id int64) (Station, error) {
	var v Station
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Machine, err = s.machines.Get(tx, id); err != nil {
			return err
		}
		if v.Type, err = s.types.Get(tx, v.Machine.TypeID); err != nil {
			return err
		}
		if v.Load, err = s.load(tx, v.Machine); err != nil {
			return err
		}
		for _, o := range s.orders.List(tx, func(o Order) bool { return o.MachineID == id && !o.Closed() }) {
			row, err := s.orderRow(tx, o)
			if err != nil {
				return err
			}
			if o.Status == OrderRunning {
				v.Running = row
				if v.Outdated, err = s.notReady(tx, v.Machine, o); err != nil {
					return err
				}
				continue
			}
			v.Next = append(v.Next, row)
		}
		sortOrders(v.Next)
		v.Checks = s.checks.List(tx, func(c Check) bool { return c.MachineID == id })
		slices.Reverse(v.Checks)
		v.Checks = v.Checks[:min(len(v.Checks), 10)]
		v.Refusals = s.refusals.List(tx, func(r Refusal) bool { return r.MachineID == id })
		slices.Reverse(v.Refusals)
		v.Refusals = v.Refusals[:min(len(v.Refusals), 10)]
		v.History = s.log.For(tx, "machine", id)
		v.History = v.History[:min(len(v.History), 20)]
		return nil
	})
	return v, err
}
