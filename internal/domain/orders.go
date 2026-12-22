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

// SaveOrder adds an order when o.ID is zero and changes it otherwise.
func (s *Service) SaveOrder(actor string, o Order) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if x, dup := s.orders.First(tx, func(x Order) bool { return x.ID != o.ID && same(x.Number, o.Number) }); dup {
			return fault.Invalid("number", "Order %s already exists.", x.Number)
		}
		p, err := s.products.Get(tx, o.ProductID)
		if err != nil || !p.Active {
			return fault.Invalid("product_id", "Choose a product that is in use.")
		}
		m, err := s.machines.Get(tx, o.MachineID)
		if err != nil || !m.Active {
			return fault.Invalid("machine_id", "Choose a machine that is in use.")
		}
		detail := fmt.Sprintf("%s, %s on %s, quantity %d", o.Number, p.Code, m.Code, o.Quantity)
		if o.ID == 0 {
			o.Status = OrderOpen
			if err := s.orders.Insert(tx, &o); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "order", o.ID, detail)
		}
		old, err := s.orders.Get(tx, o.ID)
		if err != nil {
			return err
		}
		if old.Closed() {
			return fault.Invalid("", "Order %s is %s and cannot be changed.", old.Number, old.Status)
		}
		if old.ProductID != o.ProductID || old.MachineID != o.MachineID {
			if old.Status == OrderRunning {
				return fault.Invalid("", "The order is running. Interrupt it before you change the product or the machine.")
			}
			if s.downloads.Count(tx, func(d Download) bool { return d.OrderID == o.ID && d.Open() }) > 0 {
				return fault.Invalid("", "A download for this order is going on. Wait or cancel it first.")
			}
			// Temporary values belong to the old combination.
			for _, a := range s.activeAdjustments(tx, o.ID) {
				a.Removed = true
				if err := s.adjustments.Update(tx, &a); err != nil {
					return err
				}
				detail += ", temporary values dropped"
			}
		}
		next := old
		next.Number, next.ProductID, next.MachineID, next.Quantity = o.Number, o.ProductID, o.MachineID, o.Quantity
		next.Due, next.Priority, next.Note = o.Due, o.Priority, o.Note
		if err := s.orders.Update(tx, &next); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "order", o.ID, detail)
	})
	return o.ID, err
}

func (s *Service) activeAdjustments(tx *store.Tx, orderID int64) []Adjustment {
	return s.adjustments.List(tx, func(a Adjustment) bool { return a.OrderID == orderID && !a.Removed })
}

// Adjust sets a temporary value for one order. The recipe stays as it is.
func (s *Service) Adjust(actor string, a Adjustment) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, a.OrderID)
		if err != nil {
			return err
		}
		if o.Closed() {
			return fault.Invalid("", "Order %s is %s.", o.Number, o.Status)
		}
		m, err := s.machines.Get(tx, o.MachineID)
		if err != nil {
			return err
		}
		p, err := s.params.Get(tx, a.ParamID)
		if err != nil || p.TypeID != m.TypeID || !p.Active {
			return fault.Invalid("param_id", "Choose a parameter of %s.", m.Code)
		}
		val, problem := p.Clean(a.Value)
		if problem != "" {
			return fault.Invalid("value", "%s", problem)
		}
		before := ""
		if r, ok := s.recipe(tx, o.ProductID, o.MachineID); ok {
			if v, ok := s.versionIn(tx, r.ID, Approved); ok {
				before = s.valueMap(tx, v.ID)[p.ID]
			}
		}
		if val == before {
			return fault.Invalid("value", "This is the value of the recipe already.")
		}
		for _, old := range s.activeAdjustments(tx, o.ID) {
			if old.ParamID == p.ID {
				old.Removed = true
				if err := s.adjustments.Update(tx, &old); err != nil {
					return err
				}
			}
		}
		a.Value, a.By, a.Removed = val, actor, false
		if err := s.adjustments.Insert(tx, &a); err != nil {
			return err
		}
		o.AdjustedAt = time.Now().UTC()
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "set temporary value", "order", o.ID, fmt.Sprintf("%s %s instead of %s: %s", p.Tag, show(p.Kind, val), dash(show(p.Kind, before)), a.Reason))
	})
}

// RemoveAdjustment goes back to the value of the recipe.
func (s *Service) RemoveAdjustment(actor string, id int64) (int64, error) {
	var orderID int64
	err := s.db.Update(func(tx *store.Tx) error {
		a, err := s.adjustments.Get(tx, id)
		if err != nil {
			return err
		}
		orderID = a.OrderID
		o, err := s.orders.Get(tx, a.OrderID)
		if err != nil {
			return err
		}
		if a.Removed || o.Closed() {
			return fault.Invalid("", "This temporary value is not in force any more.")
		}
		p, err := s.params.Get(tx, a.ParamID)
		if err != nil {
			return err
		}
		a.Removed = true
		if err := s.adjustments.Update(tx, &a); err != nil {
			return err
		}
		o.AdjustedAt = time.Now().UTC()
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed temporary value", "order", o.ID, p.Tag)
	})
	return orderID, err
}

// StartOrder begins production. It is permitted only when the machine was seen
// with exactly the settings that the order needs now.
func (s *Service) StartOrder(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.Status != OrderOpen {
			return fault.Invalid("", "Order %s is %s.", o.Number, o.Status)
		}
		m, err := s.machines.Get(tx, o.MachineID)
		if err != nil {
			return err
		}
		if other, busy := s.running(tx, m.ID); busy {
			return fault.Invalid("", "Order %s is still running on %s.", other.Number, m.Code)
		}
		reason, err := s.notReady(tx, m, o)
		if err != nil {
			return err
		}
		if reason != "" {
			return fault.Invalid("", "%s", reason)
		}
		o.Status, o.StartedBy, o.StartedAt = OrderRunning, actor, time.Now().UTC()
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "started", "order", o.ID, "on "+m.Code)
	})
}

func (s *Service) running(tx *store.Tx, machineID int64) (Order, bool) {
	return s.orders.First(tx, func(o Order) bool { return o.MachineID == machineID && o.Status == OrderRunning })
}

// notReady says why the settings in the machine do not fit the order.
func (s *Service) notReady(tx *store.Tx, m Machine, o Order) (string, error) {
	load, err := s.load(tx, m)
	if err != nil {
		return "", err
	}
	d := load.Download
	switch {
	case load.Open.ID != 0:
		return "The download is not finished yet.", nil
	case d.ID == 0 || d.OrderID != o.ID:
		return fmt.Sprintf("%s does not have the settings of order %s. Send them first.", m.Code, o.Number), nil
	case load.State == LoadUnknown:
		return "The last download did not end well: " + strings.ToLower(d.StatusText()) + ". Repeat it.", nil
	case load.State == LoadChanged:
		return "Settings were changed at the machine after the download. Repeat the download.", nil
	case o.AdjustedAt.After(d.CreatedAt):
		return "A temporary value was changed after the download. Repeat the download.", nil
	}
	v, err := s.versions.Get(tx, d.VersionID)
	if err != nil {
		return "", err
	}
	if v.Status == Withdrawn {
		return fmt.Sprintf("Recipe version %d is withdrawn since the download. Ask a process engineer before you go on.", v.No), nil
	}
	if v.Status != Approved {
		return fmt.Sprintf("Recipe version %d is %s since the download. Send the settings again.", v.No, v.Status), nil
	}
	return "", nil
}

// StopOrder ends a running order. finished false puts it back into the plan,
// for example because an urgent order goes first.
func (s *Service) StopOrder(actor string, id, made int64, finished bool, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.Status != OrderRunning {
			return fault.Invalid("", "Order %s is not running.", o.Number)
		}
		if d, open := s.openDownload(tx, o.MachineID); open && d.OrderID == o.ID {
			return fault.Invalid("", "A download for this order is going on. Wait or cancel it first.")
		}
		if finished && o.Done+made < o.Quantity && note == "" {
			return fault.Invalid("note", "The order is %d short of %d. Write why it ends now.", o.Quantity-o.Done-made, o.Quantity)
		}
		if !finished && note == "" {
			return fault.Invalid("note", "Write why the order is interrupted.")
		}
		o.Done += made
		action := "interrupted"
		o.Status = OrderOpen
		if finished {
			action, o.Status, o.EndedAt = "finished", OrderFinished, time.Now().UTC()
		}
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "order", o.ID, strings.TrimSpace(fmt.Sprintf("made %d, together %d of %d. %s", made, o.Done, o.Quantity, note)))
	})
}

// CancelOrder takes an order out of the plan.
func (s *Service) CancelOrder(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write why the order is cancelled.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.Status != OrderOpen {
			return fault.Invalid("", "Order %s is %s and cannot be cancelled.", o.Number, o.Status)
		}
		if s.downloads.Count(tx, func(d Download) bool { return d.OrderID == id && d.Open() }) > 0 {
			return fault.Invalid("", "A download for this order is going on. Wait or cancel it first.")
		}
		o.Status, o.EndedAt = OrderCancelled, time.Now().UTC()
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cancelled", "order", id, note)
	})
}

// OrderRow is an order in a list.
type OrderRow struct {
	Order   Order
	Product Product
	Machine Machine
	Version Version // approved now, ID zero when none
	Reason  string  // why the settings cannot be sent now
	Loaded  bool    // the machine has the right settings for this order
	Adjusts int
}

func (s *Service) orderRow(tx *store.Tx, o Order) (row OrderRow, err error) {
	row.Order = o
	if row.Product, err = s.products.Get(tx, o.ProductID); err != nil {
		return row, err
	}
	if row.Machine, err = s.machines.Get(tx, o.MachineID); err != nil {
		return row, err
	}
	row.Adjusts = len(s.activeAdjustments(tx, o.ID))
	if o.Closed() {
		return row, nil
	}
	p, why, err := s.plan(tx, row.Machine, o)
	if err != nil {
		return row, err
	}
	row.Version, row.Reason = p.version, why.Text
	reason, err := s.notReady(tx, row.Machine, o)
	row.Loaded = reason == ""
	return row, err
}

func sortOrders(rows []OrderRow) {
	slices.SortStableFunc(rows, func(a, b OrderRow) int {
		x, y := a.Order, b.Order
		return cmp.Or(-cmp.Compare(b2i(x.Status == OrderRunning), b2i(y.Status == OrderRunning)), cmp.Compare(x.Priority, y.Priority), x.Due.Compare(y.Due), cmp.Compare(x.ID, y.ID))
	})
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// OrderFilter selects orders.
type OrderFilter struct {
	Search    string
	MachineID int64
	Status    string // empty = open and running, "all" = every order
}

// Orders lists orders in the order of work.
func (s *Service) Orders(f OrderFilter) ([]OrderRow, error) {
	search := strings.ToLower(f.Search)
	var out []OrderRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, o := range s.orders.List(tx, func(o Order) bool {
			return (f.MachineID == 0 || o.MachineID == f.MachineID) && (f.Status == "all" || f.Status == o.Status || (f.Status == "" && !o.Closed()))
		}) {
			row, err := s.orderRow(tx, o)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(o.Number+" "+row.Product.Label()), search) {
				out = append(out, row)
			}
		}
		return nil
	})
	sortOrders(out)
	return out, err
}

// AdjustRow is a temporary value with its parameter.
type AdjustRow struct {
	Adjustment Adjustment
	Param      Param
	Recipe     string // value of the approved recipe
}

// ValueText is the temporary value for people.
func (r AdjustRow) ValueText() string { return show(r.Param.Kind, r.Adjustment.Value) }

// OrderView is everything on an order page.
type OrderView struct {
	OrderRow
	Adjustments []AdjustRow
	Params      []Param
	Downloads   []Download // newest first
	NotReady    string     // why the order cannot start, empty when it can
	History     []audit.Entry
}

// Order loads an order page.
func (s *Service) Order(id int64) (OrderView, error) {
	var v OrderView
	err := s.db.View(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if v.OrderRow, err = s.orderRow(tx, o); err != nil {
			return err
		}
		vals := s.valueMap(tx, v.Version.ID)
		for _, a := range s.adjustments.List(tx, func(a Adjustment) bool { return a.OrderID == id }) {
			p, err := s.params.Get(tx, a.ParamID)
			if err != nil {
				return err
			}
			v.Adjustments = append(v.Adjustments, AdjustRow{a, p, show(p.Kind, vals[p.ID])})
		}
		v.Params = s.activeParams(tx, v.Machine.TypeID)
		v.Downloads = s.downloads.List(tx, func(d Download) bool { return d.OrderID == id })
		slices.Reverse(v.Downloads)
		if o.Status == OrderOpen {
			if v.NotReady, err = s.notReady(tx, v.Machine, o); err != nil {
				return err
			}
			if other, busy := s.running(tx, o.MachineID); busy {
				v.NotReady = fmt.Sprintf("Order %s is still running on %s.", other.Number, v.Machine.Code)
			}
		}
		v.History = s.log.For(tx, "order", id)
		return nil
	})
	return v, err
}

// OrderByNumber finds an order for the API.
func (s *Service) OrderByNumber(number string) (Order, error) {
	var o Order
	err := s.db.View(func(tx *store.Tx) error {
		var ok bool
		if o, ok = s.orders.First(tx, func(x Order) bool { return same(x.Number, number) }); !ok {
			return store.ErrNotFound
		}
		return nil
	})
	return o, err
}

// OrderByCodes adds an order that names product and machine by their codes.
func (s *Service) OrderByCodes(actor string, o Order, product, machine string) (int64, error) {
	err := s.db.View(func(tx *store.Tx) error {
		p, ok := s.products.First(tx, func(p Product) bool { return same(p.Code, product) })
		if !ok {
			return fault.Invalid("product", "There is no product %q.", product)
		}
		m, ok := s.machines.First(tx, func(m Machine) bool { return same(m.Code, machine) })
		if !ok {
			return fault.Invalid("machine", "There is no machine %q.", machine)
		}
		o.ProductID, o.MachineID = p.ID, m.ID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return s.SaveOrder(actor, o)
}
