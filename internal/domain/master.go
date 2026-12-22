package domain

import (
	"cmp"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"zenvosoft.com/recipe-download-controller/internal/platform/audit"
	"zenvosoft.com/recipe-download-controller/internal/platform/fault"
	"zenvosoft.com/recipe-download-controller/internal/platform/store"
)

// Service is the entry point to all operations.
type Service struct {
	db          *store.DB
	log         *audit.Log
	settings    *store.Table[Settings, *Settings]
	types       *store.Table[MachineType, *MachineType]
	params      *store.Table[Param, *Param]
	machines    *store.Table[Machine, *Machine]
	products    *store.Table[Product, *Product]
	recipes     *store.Table[Recipe, *Recipe]
	versions    *store.Table[Version, *Version]
	values      *store.Table[Value, *Value]
	orders      *store.Table[Order, *Order]
	adjustments *store.Table[Adjustment, *Adjustment]
	downloads   *store.Table[Download, *Download]
	lines       *store.Table[Line, *Line]
	checks      *store.Table[Check, *Check]
	refusals    *store.Table[Refusal, *Refusal]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		settings:    store.NewTable[Settings](db, "settings"),
		types:       store.NewTable[MachineType](db, "machine_types"),
		params:      store.NewTable[Param](db, "params"),
		machines:    store.NewTable[Machine](db, "machines"),
		products:    store.NewTable[Product](db, "products"),
		recipes:     store.NewTable[Recipe](db, "recipes"),
		versions:    store.NewTable[Version](db, "versions"),
		values:      store.NewTable[Value](db, "version_values"),
		orders:      store.NewTable[Order](db, "orders"),
		adjustments: store.NewTable[Adjustment](db, "adjustments"),
		downloads:   store.NewTable[Download](db, "downloads"),
		lines:       store.NewTable[Line](db, "download_lines"),
		checks:      store.NewTable[Check](db, "checks"),
		refusals:    store.NewTable[Refusal](db, "refusals"),
	}
}

func (s *Service) limits(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return defaults()
}

// Settings returns the time limits.
func (s *Service) Settings() (v Settings, err error) {
	err = s.db.View(func(tx *store.Tx) error { v = s.limits(tx); return nil })
	return v, err
}

// SaveSettings replaces the time limits.
func (s *Service) SaveSettings(actor string, v Settings) error {
	return s.db.Update(func(tx *store.Tx) error {
		old, exists := s.settings.First(tx, nil)
		var err error
		if exists {
			v.Meta = old.Meta
			err = s.settings.Update(tx, &v)
		} else {
			err = s.settings.Insert(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", v.ID, fmt.Sprintf("pick-up %d min, result %d min", v.PickupMinutes, v.ResultMinutes))
	})
}

// SaveType adds a machine type when t.ID is zero and changes it otherwise.
func (s *Service) SaveType(actor string, t MachineType) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if x, dup := s.types.First(tx, func(x MachineType) bool { return x.ID != t.ID && same(x.Code, t.Code) }); dup {
			return fault.Invalid("code", "Machine type %s already exists.", x.Code)
		}
		if t.ID == 0 {
			t.Active = true
			if err := s.types.Insert(tx, &t); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "machine type", t.ID, t.Label())
		}
		old, err := s.types.Get(tx, t.ID)
		if err != nil {
			return err
		}
		if !t.Active && s.machines.Count(tx, func(m Machine) bool { return m.TypeID == t.ID && m.Active }) > 0 {
			return fault.Invalid("active", "Machines of this type are in use.")
		}
		t.Meta = old.Meta
		if err := s.types.Update(tx, &t); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "machine type", t.ID, t.Label()+inUse(old.Active, t.Active))
	})
	return t.ID, err
}

func inUse(old, now bool) string {
	switch {
	case old && !now:
		return ", taken out of use"
	case now && !old:
		return ", in use again"
	}
	return ""
}

// TypeRow is a machine type with its counts.
type TypeRow struct {
	Type     MachineType
	Params   int
	Machines int
}

// Types lists machine types by code.
func (s *Service) Types() ([]TypeRow, error) {
	var out []TypeRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, t := range s.types.List(tx, nil) {
			out = append(out, TypeRow{t, len(s.activeParams(tx, t.ID)), s.machines.Count(tx, func(m Machine) bool { return m.TypeID == t.ID && m.Active })})
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b TypeRow) int { return cmp.Compare(a.Type.Code, b.Type.Code) })
	return out, err
}

// TypeView is everything on the page of a machine type.
type TypeView struct {
	Type     MachineType
	Params   []Param
	Machines []Machine
	History  []audit.Entry
}

// Type loads the page of a machine type.
func (s *Service) Type(id int64) (TypeView, error) {
	var v TypeView
	err := s.db.View(func(tx *store.Tx) (err error) {
		if v.Type, err = s.types.Get(tx, id); err != nil {
			return err
		}
		v.Params = s.sortedParams(tx, func(p Param) bool { return p.TypeID == id })
		v.Machines = s.machines.List(tx, func(m Machine) bool { return m.TypeID == id })
		v.History = s.log.For(tx, "machine type", id)
		return nil
	})
	return v, err
}

func (s *Service) sortedParams(tx *store.Tx, keep func(Param) bool) []Param {
	out := s.params.List(tx, keep)
	slices.SortStableFunc(out, func(a, b Param) int { return cmp.Compare(a.Position, b.Position) })
	return out
}

func (s *Service) activeParams(tx *store.Tx, typeID int64) []Param {
	return s.sortedParams(tx, func(p Param) bool { return p.TypeID == typeID && p.Active })
}

func checkParam(p *Param) error {
	if strings.ContainsAny(p.Tag, " ,;\"\t") {
		return fault.Invalid("tag", "Use a tag without spaces, commas and quotes, for example ZONE1_TEMP.")
	}
	switch p.Kind {
	case Number:
		if p.Min > p.Max {
			return fault.Invalid("max", "The highest value is below the lowest value.")
		}
		if p.Tolerance < 0 || (p.Tolerance > 0 && p.Tolerance > p.Max-p.Min) {
			return fault.Invalid("tolerance", "The tolerance is larger than the whole permitted range.")
		}
	case Switch, Text:
		p.Min, p.Max, p.Tolerance, p.Decimals, p.Unit = 0, 0, 0, 0, ""
	default:
		return fault.Invalid("kind", "Choose the kind of value.")
	}
	if !p.HasRegister {
		p.Register, p.Encoding, p.Factor = 0, "", 0
		return nil
	}
	if p.Kind == Text {
		return fault.Invalid("register", "Text cannot be sent over Modbus. Leave the register empty.")
	}
	if p.Kind == Switch {
		p.Encoding, p.Factor = Uint16, 1
	}
	if p.Encoding == "" {
		return fault.Invalid("encoding", "Choose how the value is stored in the register.")
	}
	if p.Factor == 0 {
		return fault.Invalid("factor", "The factor cannot be 0.")
	}
	if p.Register+words(p.Encoding)-1 > 65535 {
		return fault.Invalid("register", "The value does not fit behind this register number.")
	}
	for _, v := range []float64{p.Min, p.Max} {
		if _, err := encode(v, p.Factor, p.Encoding, false); err != nil {
			return fault.Invalid("encoding", "The limit %s with factor %s: %v.", trim(v), trim(p.Factor), err)
		}
	}
	return nil
}

// SaveParam adds a parameter when p.ID is zero and changes it otherwise.
func (s *Service) SaveParam(actor string, p Param) (int64, error) {
	if err := checkParam(&p); err != nil {
		return 0, err
	}
	err := s.db.Update(func(tx *store.Tx) error {
		t, err := s.types.Get(tx, p.TypeID)
		if err != nil {
			return err
		}
		if p.ID == 0 {
			p.Active = true
		}
		for _, x := range s.params.List(tx, func(x Param) bool { return x.TypeID == p.TypeID && x.ID != p.ID }) {
			if same(x.Tag, p.Tag) {
				return fault.Invalid("tag", "The tag %s already exists for this machine type.", x.Tag)
			}
			if p.Active && x.Active && p.HasRegister && x.HasRegister && p.Register < x.Register+words(x.Encoding) && x.Register < p.Register+words(p.Encoding) {
				return fault.Invalid("register", "The registers overlap with %s.", x.Tag)
			}
		}
		if p.ID == 0 {
			if p.Position == 0 {
				p.Position = int64(s.params.Count(tx, func(x Param) bool { return x.TypeID == p.TypeID })+1) * 10
			}
			if err := s.params.Insert(tx, &p); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "added parameter", "machine type", t.ID, p.Tag+", "+p.Limits())
		}
		old, err := s.params.Get(tx, p.ID)
		if err != nil {
			return err
		}
		if old.Kind != p.Kind && s.values.Count(tx, func(v Value) bool { return v.ParamID == p.ID }) > 0 {
			return fault.Invalid("kind", "Recipes use this parameter. Take it out of use and add a new one instead.")
		}
		p.Meta = old.Meta
		if err := s.params.Update(tx, &p); err != nil {
			return err
		}
		detail := p.Tag
		if old.Limits() != p.Limits() {
			detail += ", limits " + old.Limits() + " -> " + p.Limits()
		}
		if old.Tolerance != p.Tolerance {
			detail += ", tolerance " + trim(old.Tolerance) + " -> " + trim(p.Tolerance)
		}
		return s.log.Add(tx, actor, "changed parameter", "machine type", t.ID, detail+inUse(old.Active, p.Active))
	})
	return p.ID, err
}

// Param returns one parameter.
func (s *Service) Param(id int64) (p Param, err error) {
	err = s.db.View(func(tx *store.Tx) error { p, err = s.params.Get(tx, id); return err })
	return p, err
}

// SaveMachine adds a machine when m.ID is zero and changes it otherwise.
func (s *Service) SaveMachine(actor string, m Machine) (int64, error) {
	switch m.Method {
	case ByModbus:
		host, port, err := net.SplitHostPort(m.Address)
		n, perr := strconv.Atoi(port)
		if err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
			return 0, fault.Invalid("address", "Enter address and port, for example 192.168.10.21:502.")
		}
	case ByGateway, ByHand:
		m.Address, m.Unit, m.LowWordFirst, m.HasReady, m.ReadyRegister = "", 0, false, false, 0
	default:
		return 0, fault.Invalid("method", "Choose how the settings get to the machine.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if x, dup := s.machines.First(tx, func(x Machine) bool { return x.ID != m.ID && same(x.Code, m.Code) }); dup {
			return fault.Invalid("code", "Machine %s already exists.", x.Code)
		}
		t, err := s.types.Get(tx, m.TypeID)
		if err != nil {
			return fault.Invalid("type_id", "Choose a machine type.")
		}
		if m.ID == 0 {
			if !t.Active {
				return fault.Invalid("type_id", "Machine type %s is not in use.", t.Code)
			}
			m.Active = true
			if err := s.machines.Insert(tx, &m); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "machine", m.ID, m.Label()+", "+m.MethodText())
		}
		old, err := s.machines.Get(tx, m.ID)
		if err != nil {
			return err
		}
		if old.TypeID != m.TypeID && s.recipes.Count(tx, func(r Recipe) bool { return r.MachineID == m.ID }) > 0 {
			return fault.Invalid("type_id", "This machine has recipes for its present type. Add a new machine instead.")
		}
		if _, open := s.openDownload(tx, m.ID); open && (old.Method != m.Method || old.Address != m.Address || !m.Active) {
			return fault.Invalid("", "A download to this machine is going on. Wait or cancel it first.")
		}
		if !m.Active && s.orders.Count(tx, func(o Order) bool { return o.MachineID == m.ID && !o.Closed() }) > 0 {
			return fault.Invalid("active", "This machine has open orders. Move or cancel them first.")
		}
		m.Meta = old.Meta
		if err := s.machines.Update(tx, &m); err != nil {
			return err
		}
		detail := m.Label() + ", " + m.MethodText()
		if m.Address != "" {
			detail += " " + m.Address
		}
		return s.log.Add(tx, actor, "changed", "machine", m.ID, detail+inUse(old.Active, m.Active))
	})
	return m.ID, err
}

// Machine returns one machine.
func (s *Service) Machine(id int64) (m Machine, err error) {
	err = s.db.View(func(tx *store.Tx) error { m, err = s.machines.Get(tx, id); return err })
	return m, err
}

// MachineByCode finds a machine for the API.
func (s *Service) MachineByCode(code string) (m Machine, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		var ok bool
		if m, ok = s.machines.First(tx, func(x Machine) bool { return same(x.Code, code) }); !ok {
			return store.ErrNotFound
		}
		return nil
	})
	return m, err
}

// Machines lists machines by code.
func (s *Service) Machines(activeOnly bool) (out []Machine, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out = s.machines.List(tx, func(m Machine) bool { return !activeOnly || m.Active })
		return nil
	})
	slices.SortStableFunc(out, func(a, b Machine) int { return cmp.Compare(a.Code, b.Code) })
	return out, err
}

// SaveProduct adds a product when p.ID is zero and changes it otherwise.
func (s *Service) SaveProduct(actor string, p Product) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if x, dup := s.products.First(tx, func(x Product) bool { return x.ID != p.ID && same(x.Code, p.Code) }); dup {
			return fault.Invalid("code", "Product %s already exists.", x.Code)
		}
		if p.ID == 0 {
			p.Active = true
			if err := s.products.Insert(tx, &p); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "product", p.ID, p.Label())
		}
		old, err := s.products.Get(tx, p.ID)
		if err != nil {
			return err
		}
		if !p.Active && s.orders.Count(tx, func(o Order) bool { return o.ProductID == p.ID && !o.Closed() }) > 0 {
			return fault.Invalid("active", "This product has open orders.")
		}
		p.Meta = old.Meta
		if err := s.products.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "product", p.ID, p.Label()+inUse(old.Active, p.Active))
	})
	return p.ID, err
}

// Product returns one product.
func (s *Service) Product(id int64) (p Product, err error) {
	err = s.db.View(func(tx *store.Tx) error { p, err = s.products.Get(tx, id); return err })
	return p, err
}

// Products lists products by code.
func (s *Service) Products(search string, activeOnly bool) (out []Product, err error) {
	search = strings.ToLower(search)
	err = s.db.View(func(tx *store.Tx) error {
		out = s.products.List(tx, func(p Product) bool {
			return (p.Active || !activeOnly) && strings.Contains(strings.ToLower(p.Label()), search)
		})
		return nil
	})
	slices.SortStableFunc(out, func(a, b Product) int { return cmp.Compare(a.Code, b.Code) })
	return out, err
}
