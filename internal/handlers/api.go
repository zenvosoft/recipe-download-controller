package handlers

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"zenvosoft.com/recipe-download-controller/internal/domain"
	"zenvosoft.com/recipe-download-controller/internal/platform/auth"
	"zenvosoft.com/recipe-download-controller/internal/platform/fault"
	"zenvosoft.com/recipe-download-controller/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("GET /api/v1/machines/{code}", auth.Viewer, h.apiMachine)
	app.API("POST /api/v1/machines/{code}/request", auth.Operator, h.apiRequest)
	app.API("POST /api/v1/machines/{code}/take", auth.Operator, h.apiTake)
	app.API("POST /api/v1/machines/{code}/check", auth.Operator, h.apiCheck)
	app.API("GET /api/v1/downloads/{id}", auth.Viewer, h.apiDownload)
	app.API("POST /api/v1/downloads/{id}/result", auth.Operator, h.apiResult)
	app.API("POST /api/v1/orders", auth.Supervisor, h.apiOrderAdd)
	app.API("GET /api/v1/orders/{number}", auth.Viewer, h.apiOrder)
}

func (h *handler) apiMachine(c *web.Ctx) error {
	m, err := h.svc.MachineByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	v, err := h.svc.Station(m.ID)
	if err != nil {
		return err
	}
	out := map[string]any{"machine": m.Code, "method": m.Method, "active": m.Active, "settings": v.Load.State}
	if v.Load.Download.ID != 0 {
		out["download"], out["order"], out["recipe_version"] = v.Load.Download.ID, v.Load.Order.Number, v.Load.Version.No
	}
	if v.Running.Order.ID != 0 {
		out["running"] = v.Running.Order.Number
	}
	if v.Load.Open.ID != 0 {
		out["in_transfer"] = v.Load.Open.ID
	}
	return c.JSON(http.StatusOK, out)
}

type apiLine struct {
	Tag       string  `json:"tag"`
	Value     any     `json:"value"`
	Unit      string  `json:"unit,omitempty"`
	Critical  bool    `json:"critical"`
	Tolerance float64 `json:"tolerance"`
	Actual    any     `json:"actual,omitempty"`
	State     string  `json:"state,omitempty"`
}

// native gives a stored value the matching JSON type.
func native(kind, v string) any {
	switch kind {
	case domain.Number:
		if n, err := strconv.ParseFloat(v, 64); err == nil {
			return n
		}
	case domain.Switch:
		return v == "1"
	}
	return v
}

func downloadJSON(v domain.DownloadView) map[string]any {
	lines := make([]apiLine, 0, len(v.Lines))
	for _, l := range v.Lines {
		x := apiLine{Tag: l.Tag, Value: native(l.Kind, l.Target), Unit: l.Unit, Critical: l.Critical, Tolerance: l.Tolerance, State: l.State}
		if !l.ReadAt.IsZero() {
			x.Actual = native(l.Kind, l.Actual)
		}
		lines = append(lines, x)
	}
	return map[string]any{"id": v.Download.ID, "machine": v.Machine.Code, "order": v.Order.Number, "product": v.Product.Code, "recipe_version": v.Version.No,
		"status": v.Download.Status, "message": v.Download.Message, "values": lines}
}

func (h *handler) apiRequest(c *web.Ctx) error {
	var in struct {
		Order string `json:"order"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	m, err := h.svc.MachineByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	id, err := h.svc.Request(c.Actor(), m.ID, in.Order)
	if err != nil {
		return err
	}
	if m.Method == domain.ByModbus {
		if err := h.svc.Transmit(c.Actor(), id); err != nil {
			return err
		}
	}
	v, err := h.svc.Download(id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, downloadJSON(v))
}

func (h *handler) apiTake(c *web.Ctx) error {
	m, err := h.svc.MachineByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	v, err := h.svc.Take(c.Actor(), m.ID)
	if err != nil {
		return err
	}
	if v.Download.ID == 0 {
		return c.JSON(http.StatusOK, map[string]any{"download": nil})
	}
	return c.JSON(http.StatusOK, map[string]any{"download": downloadJSON(v)})
}

// texts turns JSON values into the text form that the service compares.
func texts(in map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(in))
	for tag, v := range in {
		switch x := v.(type) {
		case string:
			out[tag] = x
		case bool:
			out[tag] = strconv.FormatBool(x)
		case float64:
			out[tag] = web.FormatFloat(x)
		default:
			return nil, fault.Invalid("", "The value of %s must be a number, text, true or false.", tag)
		}
	}
	return out, nil
}

func (h *handler) apiResult(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	var in struct {
		Actuals map[string]any `json:"actuals"`
		Error   string         `json:"error"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if in.Error != "" {
		if utf8.RuneCountInString(in.Error) > 500 {
			return fault.Invalid("error", "error may have 500 characters.")
		}
		err = h.svc.Fail(c.Actor(), id, in.Error, true)
	} else {
		var actuals map[string]string
		if actuals, err = texts(in.Actuals); err == nil {
			err = h.svc.Result(c.Actor(), id, actuals)
		}
	}
	if err != nil {
		return err
	}
	v, err := h.svc.Download(id)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, downloadJSON(v))
}

func (h *handler) apiDownload(c *web.Ctx) error {
	v, err := h.download(c)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, downloadJSON(v))
}

func (h *handler) apiCheck(c *web.Ctx) error {
	var in struct {
		Actuals map[string]any `json:"actuals"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	m, err := h.svc.MachineByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	actuals, err := texts(in.Actuals)
	if err != nil {
		return err
	}
	k, err := h.svc.CheckMachine(c.Actor(), "api", m.ID, actuals)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"check": k.ID, "compared": k.Compared, "different": k.Different, "detail": k.Detail})
}

func (h *handler) apiOrderAdd(c *web.Ctx) error {
	var in struct {
		Number   string `json:"number"`
		Product  string `json:"product"`
		Machine  string `json:"machine"`
		Quantity int64  `json:"quantity"`
		Due      string `json:"due"` // YYYY-MM-DD
		Priority int64  `json:"priority"`
		Note     string `json:"note"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	due, err := time.ParseInLocation("2006-01-02", in.Due, time.Local)
	if err != nil {
		return fault.Invalid("due", "due must be a date such as 2026-05-31.")
	}
	if in.Priority == 0 {
		in.Priority = 5
	}
	f := web.NewForm(map[string]string{"number": in.Number, "quantity": fmt.Sprint(in.Quantity), "priority": fmt.Sprint(in.Priority), "note": in.Note})
	o := domain.Order{Number: f.Text("number", "number", 40, true), Quantity: f.Int("quantity", "quantity", 1, 1e9, true), Priority: f.Int("priority", "priority", 1, 9, true), Note: f.Text("note", "note", 500, false), Due: due}
	if !f.OK() {
		return formFault(f)
	}
	id, err := h.svc.OrderByCodes(c.Actor(), o, in.Product, in.Machine)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, map[string]any{"id": id, "number": o.Number, "status": domain.OrderOpen})
}

func (h *handler) apiOrder(c *web.Ctx) error {
	o, err := h.svc.OrderByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	v, err := h.svc.Order(o.ID)
	if err != nil {
		return err
	}
	out := map[string]any{"number": o.Number, "product": v.Product.Code, "machine": v.Machine.Code, "status": o.Status, "quantity": o.Quantity, "made": o.Done, "priority": o.Priority, "due": web.FormatDate(o.Due)}
	if !o.Closed() {
		out["settings_in_machine"] = v.Loaded
		if v.Reason != "" {
			out["reason"] = v.Reason
		}
		if v.Version.ID != 0 {
			out["recipe_version"] = v.Version.No
		}
	}
	return c.JSON(http.StatusOK, out)
}
