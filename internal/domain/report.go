package domain

import (
	"cmp"
	"slices"
	"time"

	"zenvosoft.com/recipe-download-controller/internal/platform/store"
)

// MachineRow is a machine on the overview.
type MachineRow struct {
	Machine Machine
	Type    MachineType
	Load    Load
	Running Order
	Waiting int // open orders
}

// Overview is the start page after sign-in.
type Overview struct {
	Machines  []MachineRow
	Attention int        // machines whose settings are uncertain or changed
	Transfers int        // downloads that are going on
	Blocked   []OrderRow // open orders that cannot get settings
	Decisions []RecipeRow
	Today     int // downloads requested today
	TodayGood int
}

// startOfDay is local midnight.
func startOfDay(t time.Time) time.Time {
	t = t.Local()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// Overview loads the overview.
func (s *Service) Overview() (Overview, error) {
	var v Overview
	day := startOfDay(time.Now())
	err := s.db.View(func(tx *store.Tx) error {
		for _, m := range s.machines.List(tx, func(m Machine) bool { return m.Active }) {
			row := MachineRow{Machine: m}
			var err error
			if row.Type, err = s.types.Get(tx, m.TypeID); err != nil {
				return err
			}
			if row.Load, err = s.load(tx, m); err != nil {
				return err
			}
			row.Running, _ = s.running(tx, m.ID)
			row.Waiting = s.orders.Count(tx, func(o Order) bool { return o.MachineID == m.ID && o.Status == OrderOpen })
			if row.Load.State == LoadUnknown && row.Load.Open.ID == 0 || row.Load.State == LoadChanged {
				v.Attention++
			}
			if row.Load.Open.ID != 0 {
				v.Transfers++
			}
			v.Machines = append(v.Machines, row)
		}
		for _, o := range s.orders.List(tx, func(o Order) bool { return o.Status == OrderOpen }) {
			row, err := s.orderRow(tx, o)
			if err != nil {
				return err
			}
			// A busy machine solves itself. Everything else needs somebody.
			_, why, err := s.plan(tx, row.Machine, o)
			if err != nil {
				return err
			}
			if why.Text != "" && why.Kind != WhyBusy {
				v.Blocked = append(v.Blocked, row)
			}
		}
		sortOrders(v.Blocked)
		for _, r := range s.recipes.List(tx, nil) {
			row, err := s.recipeRow(tx, r)
			if err != nil {
				return err
			}
			if row.Open.Status == Submitted {
				v.Decisions = append(v.Decisions, row)
			}
		}
		for _, d := range s.downloads.List(tx, func(d Download) bool { return !d.CreatedAt.Before(day) }) {
			v.Today++
			if d.Good() {
				v.TodayGood++
			}
		}
		return nil
	})
	slices.SortStableFunc(v.Machines, func(a, b MachineRow) int { return cmp.Compare(a.Machine.Code, b.Machine.Code) })
	return v, err
}

// Count is a named number.
type Count struct {
	Label string
	N     int
}

func counts(m map[string]int, limit int) []Count {
	out := make([]Count, 0, len(m))
	for k, n := range m {
		out = append(out, Count{k, n})
	}
	slices.SortFunc(out, func(a, b Count) int { return cmp.Or(-cmp.Compare(a.N, b.N), cmp.Compare(a.Label, b.Label)) })
	return out[:min(len(out), limit)]
}

// MachineReport is one machine in the report.
type MachineReport struct {
	Machine Machine
	Tally
	Checks    int
	Different int
}

// Tally counts downloads.
type Tally struct {
	Requested  int
	Ended      int // with a first result: verified, different, failed or expired
	FirstTime  int // verified by the first result
	Mismatches int // first result was a difference
	Failures   int // first result was a failure or no answer
	times      []time.Duration
}

// FirstRate is downloads right the first time in percent of the ended ones.
func (t Tally) FirstRate() float64 {
	if t.Ended == 0 {
		return 0
	}
	return 100 * float64(t.FirstTime) / float64(t.Ended)
}

// Median is the middle time from the request to a good end.
func (t Tally) Median() time.Duration {
	if len(t.times) == 0 {
		return 0
	}
	list := slices.Clone(t.times)
	slices.Sort(list)
	n := len(list)
	if n%2 == 1 {
		return list[n/2]
	}
	return (list[n/2-1] + list[n/2]) / 2
}

func (t *Tally) add(d Download) {
	t.Requested++
	switch d.FirstResult {
	case Verified:
		t.FirstTime++
	case Mismatch:
		t.Mismatches++
	case Failed, Expired:
		t.Failures++
	}
	if d.FirstResult != "" {
		t.Ended++
	}
	if d.Good() {
		t.times = append(t.times, d.Took())
	}
}

// Report covers downloads, checks and refusals that began in a period.
type Report struct {
	Tally
	Machines  []MachineReport
	Refused   []Count
	Params    []Count // tags with most differences
	Adjusted  []Count // tags with most temporary values
	Refusals  int
	Checks    int
	Different int
}

// Report counts what happened from from (included) to to (not included).
func (s *Service) Report(from, to time.Time) (Report, error) {
	var r Report
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	err := s.db.View(func(tx *store.Tx) error {
		per := map[int64]*MachineReport{}
		for _, m := range s.machines.List(tx, nil) {
			per[m.ID] = &MachineReport{Machine: m}
		}
		mine := map[int64]string{}
		for _, d := range s.downloads.List(tx, func(d Download) bool { return in(d.CreatedAt) }) {
			r.add(d)
			if p := per[d.MachineID]; p != nil {
				p.add(d)
				mine[d.ID] = p.Machine.Code
			}
		}
		params := map[string]int{}
		for _, l := range s.lines.List(tx, func(l Line) bool { return l.Diffs > 0 && mine[l.DownloadID] != "" }) {
			params[mine[l.DownloadID]+" "+l.Tag] += int(l.Diffs)
		}
		r.Params = counts(params, 10)
		for _, c := range s.checks.List(tx, func(c Check) bool { return in(c.CreatedAt) }) {
			r.Checks++
			p := per[c.MachineID]
			if p != nil {
				p.Checks++
			}
			if c.Different > 0 {
				r.Different++
				if p != nil {
					p.Different++
				}
			}
		}
		refused := map[string]int{}
		for _, x := range s.refusals.List(tx, func(x Refusal) bool { return in(x.CreatedAt) }) {
			r.Refusals++
			refused[KindText(x.Kind)]++
		}
		r.Refused = counts(refused, 10)
		adjusted := map[string]int{}
		for _, a := range s.adjustments.List(tx, func(a Adjustment) bool { return in(a.CreatedAt) }) {
			p, err := s.params.Get(tx, a.ParamID)
			if err != nil {
				return err
			}
			o, err := s.orders.Get(tx, a.OrderID)
			if err != nil {
				return err
			}
			prod, err := s.products.Get(tx, o.ProductID)
			if err != nil {
				return err
			}
			adjusted[prod.Code+" "+p.Tag]++
		}
		r.Adjusted = counts(adjusted, 10)
		for _, p := range per {
			if p.Requested > 0 || p.Checks > 0 {
				r.Machines = append(r.Machines, *p)
			}
		}
		return nil
	})
	slices.SortFunc(r.Machines, func(a, b MachineReport) int { return cmp.Compare(a.Machine.Code, b.Machine.Code) })
	return r, err
}
