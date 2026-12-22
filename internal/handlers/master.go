package handlers

import (
	"strconv"

	"zenvosoft.com/recipe-download-controller/internal/domain"
	"zenvosoft.com/recipe-download-controller/internal/platform/auth"
	"zenvosoft.com/recipe-download-controller/internal/platform/web"
)

func (h *handler) registerMaster(app *web.App) {
	app.Page("GET /types", auth.Viewer, h.typeList)
	app.Page("GET /types/new", auth.Supervisor, h.typeNew)
	app.Page("POST /types/new", auth.Supervisor, h.typeSave)
	app.Page("GET /types/{id}", auth.Viewer, h.typeShow)
	app.Page("GET /types/{id}/edit", auth.Supervisor, h.typeEdit)
	app.Page("POST /types/{id}/edit", auth.Supervisor, h.typeSave)
	app.Page("GET /types/{id}/param", auth.Supervisor, h.paramNew)
	app.Page("POST /types/{id}/param", auth.Supervisor, h.paramAdd)
	app.Page("GET /params/{id}/edit", auth.Supervisor, h.paramEdit)
	app.Page("POST /params/{id}/edit", auth.Supervisor, h.paramSave)

	app.Page("GET /products", auth.Viewer, h.productList)
	app.Page("GET /products/new", auth.Supervisor, h.productNew)
	app.Page("POST /products/new", auth.Supervisor, h.productSave)
	app.Page("GET /products/{id}/edit", auth.Supervisor, h.productEdit)
	app.Page("POST /products/{id}/edit", auth.Supervisor, h.productSave)
}

// simpleForm is the page data of forms with a few fields.
type simpleForm struct {
	F  *web.Form
	ID int64
}

func (h *handler) typeList(c *web.Ctx) error {
	rows, err := h.svc.Types()
	if err != nil {
		return err
	}
	return c.Render("types", "Machine types", rows)
}

func (h *handler) typeNew(c *web.Ctx) error {
	return c.Render("type_form", "Add machine type", simpleForm{web.NewForm(nil), 0})
}

func (h *handler) machineType(c *web.Ctx) (domain.TypeView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.TypeView{}, err
	}
	return h.svc.Type(id)
}

func (h *handler) typeShow(c *web.Ctx) error {
	v, err := h.machineType(c)
	if err != nil {
		return err
	}
	return c.Render("type", "Machine type "+v.Type.Code, v)
}

func (h *handler) typeEdit(c *web.Ctx) error {
	v, err := h.machineType(c)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": v.Type.Code, "name": v.Type.Name, "active": web.Checked(v.Type.Active)})
	return c.Render("type_form", "Edit "+v.Type.Code, simpleForm{f, v.Type.ID})
}

func (h *handler) typeSave(c *web.Ctx) error {
	f := c.Form()
	t := domain.MachineType{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, false), Active: f.Bool("active")}
	title := "Add machine type"
	if c.R.PathValue("id") != "" {
		v, err := h.machineType(c)
		if err != nil {
			return err
		}
		t.ID, title = v.Type.ID, "Edit "+v.Type.Code
	}
	if f.OK() {
		id, err := h.svc.SaveType(c.Actor(), t)
		if err == nil {
			return c.Redirect(path("types", id), "ok", "Machine type saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("type_form", title, simpleForm{f, t.ID})
}

var (
	kinds     = []web.Option{{Value: domain.Number, Label: "Number"}, {Value: domain.Switch, Label: "On or off"}, {Value: domain.Text, Label: "Text, e.g. a program name"}}
	encodings = []web.Option{{Value: domain.Uint16, Label: "16 bit, 0 to 65535"}, {Value: domain.Int16, Label: "16 bit with sign"}, {Value: domain.Uint32, Label: "32 bit, two registers"},
		{Value: domain.Int32, Label: "32 bit with sign, two registers"}, {Value: domain.Float32, Label: "Float, two registers"}}
)

type paramForm struct {
	F                *web.Form
	ID               int64
	Type             domain.MachineType
	Kinds, Encodings []web.Option
}

func (h *handler) paramNew(c *web.Ctx) error {
	v, err := h.machineType(c)
	if err != nil {
		return err
	}
	return c.Render("param_form", "Add parameter to "+v.Type.Code, paramForm{web.NewForm(map[string]string{"kind": domain.Number, "decimals": "0", "factor": "1", "critical": "on"}), 0, v.Type, kinds, encodings})
}

const big = 1e12

func readParam(f *web.Form) domain.Param {
	p := domain.Param{
		Tag: f.Text("tag", "Tag", 40, true), Name: f.Text("name", "Name", 80, true), Group: f.Text("group", "Group", 40, false), Unit: f.Text("unit", "Unit", 15, false),
		Kind: f.Choice("kind", "Kind", kinds, true), Decimals: f.Int("decimals", "Decimals", 0, 6, false), Position: f.Int("position", "Position", 0, 100000, false),
		Tolerance: f.Float("tolerance", "Tolerance", 0, big, false), Critical: f.Bool("critical"), Active: f.Bool("active"),
		HasRegister: f.Get("register") != "", Register: f.Int("register", "Register", 0, 65535, false), Encoding: f.Choice("encoding", "Encoding", encodings, false),
		Factor: f.Float("factor", "Factor", -1e6, 1e6, false),
	}
	number := p.Kind == domain.Number
	p.Min, p.Max = f.Float("min", "Lowest value", -big, big, number), f.Float("max", "Highest value", -big, big, number)
	return p
}

func (h *handler) paramAdd(c *web.Ctx) error {
	v, err := h.machineType(c)
	if err != nil {
		return err
	}
	f := c.Form()
	p := readParam(f)
	p.TypeID = v.Type.ID
	return h.paramStore(c, f, p, v.Type, "Add parameter to "+v.Type.Code)
}

func (h *handler) paramStore(c *web.Ctx, f *web.Form, p domain.Param, t domain.MachineType, title string) error {
	if f.OK() {
		_, err := h.svc.SaveParam(c.Actor(), p)
		if err == nil {
			return c.Redirect(path("types", t.ID), "ok", "Parameter "+p.Tag+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("param_form", title, paramForm{f, p.ID, t, kinds, encodings})
}

func (h *handler) paramWithType(c *web.Ctx) (domain.Param, domain.MachineType, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.Param{}, domain.MachineType{}, err
	}
	p, err := h.svc.Param(id)
	if err != nil {
		return p, domain.MachineType{}, err
	}
	v, err := h.svc.Type(p.TypeID)
	return p, v.Type, err
}

func (h *handler) paramEdit(c *web.Ctx) error {
	p, t, err := h.paramWithType(c)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"tag": p.Tag, "name": p.Name, "group": p.Group, "unit": p.Unit, "kind": p.Kind, "decimals": strconv.FormatInt(p.Decimals, 10),
		"position": strconv.FormatInt(p.Position, 10), "critical": web.Checked(p.Critical), "active": web.Checked(p.Active), "factor": "1"})
	if p.Kind == domain.Number {
		f.Values.Set("min", web.FormatFloat(p.Min))
		f.Values.Set("max", web.FormatFloat(p.Max))
		f.Values.Set("tolerance", web.FormatFloat(p.Tolerance))
	}
	if p.HasRegister {
		f.Values.Set("register", strconv.FormatInt(p.Register, 10))
		f.Values.Set("encoding", p.Encoding)
		f.Values.Set("factor", web.FormatFloat(p.Factor))
	}
	return c.Render("param_form", "Edit "+p.Tag, paramForm{f, p.ID, t, kinds, encodings})
}

func (h *handler) paramSave(c *web.Ctx) error {
	old, t, err := h.paramWithType(c)
	if err != nil {
		return err
	}
	f := c.Form()
	p := readParam(f)
	p.ID, p.TypeID = old.ID, old.TypeID
	return h.paramStore(c, f, p, t, "Edit "+old.Tag)
}

var methods = []web.Option{{Value: domain.ByGateway, Label: "Gateway fetches them through the API"}, {Value: domain.ByModbus, Label: "Written over Modbus TCP"}, {Value: domain.ByHand, Label: "Typed at the control"}}

type machineForm struct {
	F              *web.Form
	ID             int64
	Types, Methods []web.Option
}

func (h *handler) machineForm(f *web.Form, id int64) (machineForm, error) {
	d := machineForm{F: f, ID: id, Methods: methods}
	rows, err := h.svc.Types()
	for _, r := range rows {
		if r.Type.Active || f.Get("type_id") == web.IDString(r.Type.ID) {
			d.Types = append(d.Types, web.Option{Value: web.IDString(r.Type.ID), Label: r.Type.Label()})
		}
	}
	return d, err
}

func (h *handler) machineList(c *web.Ctx) error {
	list, err := h.svc.Machines(false)
	if err != nil {
		return err
	}
	rows, err := h.svc.Types()
	if err != nil {
		return err
	}
	types := map[int64]domain.MachineType{}
	for _, r := range rows {
		types[r.Type.ID] = r.Type
	}
	return c.Render("machines", "Machines", struct {
		Rows  []domain.Machine
		Types map[int64]domain.MachineType
	}{list, types})
}

func (h *handler) machineNew(c *web.Ctx) error {
	d, err := h.machineForm(web.NewForm(map[string]string{"unit": "1"}), 0)
	if err != nil {
		return err
	}
	return c.Render("machine_form", "Add machine", d)
}

func (h *handler) machineEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := h.svc.Machine(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": m.Code, "name": m.Name, "type_id": web.IDString(m.TypeID), "method": m.Method, "address": m.Address,
		"unit": strconv.FormatInt(m.Unit, 10), "low_word_first": web.Checked(m.LowWordFirst), "active": web.Checked(m.Active)})
	if m.HasReady {
		f.Values.Set("ready", strconv.FormatInt(m.ReadyRegister, 10))
	}
	d, err := h.machineForm(f, id)
	if err != nil {
		return err
	}
	return c.Render("machine_form", "Edit "+m.Code, d)
}

func (h *handler) machineSave(c *web.Ctx) error {
	f := c.Form()
	m := domain.Machine{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, false), TypeID: f.ID("type_id", "Machine type", true),
		Method: f.Choice("method", "Way of sending", methods, true), Address: f.Text("address", "Address", 100, false), Unit: f.Int("unit", "Unit number", 0, 255, false),
		LowWordFirst: f.Bool("low_word_first"), HasReady: f.Get("ready") != "", ReadyRegister: f.Int("ready", "Ready register", 0, 65535, false), Active: f.Bool("active")}
	title := "Add machine"
	if c.R.PathValue("id") != "" {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		old, err := h.svc.Machine(id)
		if err != nil {
			return err
		}
		m.ID, title = id, "Edit "+old.Code
	}
	if f.OK() {
		id, err := h.svc.SaveMachine(c.Actor(), m)
		if err == nil {
			return c.Redirect(path("machines", id), "ok", "Machine saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.machineForm(f, m.ID)
	if err != nil {
		return err
	}
	return c.RenderInvalid("machine_form", title, d)
}

func (h *handler) productList(c *web.Ctx) error {
	f := queryForm(c, "q")
	list, err := h.svc.Products(f.Get("q"), false)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, list, 50)
	return c.Render("products", "Products", struct {
		F     *web.Form
		Rows  []domain.Product
		Pager web.Pager
	}{f, items, pager})
}

func (h *handler) productNew(c *web.Ctx) error {
	return c.Render("product_form", "Add product", simpleForm{web.NewForm(nil), 0})
}

func (h *handler) product(c *web.Ctx) (domain.Product, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.Product{}, err
	}
	return h.svc.Product(id)
}

func (h *handler) productEdit(c *web.Ctx) error {
	p, err := h.product(c)
	if err != nil {
		return err
	}
	return c.Render("product_form", "Edit "+p.Code, simpleForm{web.NewForm(map[string]string{"code": p.Code, "name": p.Name, "active": web.Checked(p.Active)}), p.ID})
}

func (h *handler) productSave(c *web.Ctx) error {
	f := c.Form()
	p := domain.Product{Code: f.Text("code", "Code", 40, true), Name: f.Text("name", "Name", 100, false), Active: f.Bool("active")}
	title := "Add product"
	if c.R.PathValue("id") != "" {
		old, err := h.product(c)
		if err != nil {
			return err
		}
		p.ID, title = old.ID, "Edit "+old.Code
	}
	if f.OK() {
		_, err := h.svc.SaveProduct(c.Actor(), p)
		if err == nil {
			return c.Redirect("/products", "ok", "Product "+p.Code+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("product_form", title, simpleForm{f, p.ID})
}
