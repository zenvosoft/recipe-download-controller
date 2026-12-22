package handlers

import (
	"fmt"
	"strconv"
	"strings"

	"zenvosoft.com/recipe-download-controller/internal/domain"
	"zenvosoft.com/recipe-download-controller/internal/platform/web"
)

var orderStates = []web.Option{
	{Value: domain.OrderOpen, Label: "Open"}, {Value: domain.OrderRunning, Label: "Running"},
	{Value: domain.OrderFinished, Label: "Finished"}, {Value: domain.OrderCancelled, Label: "Cancelled"}, {Value: "all", Label: "All orders"},
}

func orderFilter(f *web.Form) domain.OrderFilter {
	return domain.OrderFilter{Search: f.Get("q"), MachineID: f.ID("machine", "Machine", false), Status: f.Choice("status", "State", orderStates, false)}
}

func (h *handler) orderList(c *web.Ctx) error {
	f := queryForm(c, "q", "machine", "status")
	machines, err := h.machineOptions(false)
	if err != nil {
		return err
	}
	rows, err := h.svc.Orders(orderFilter(f))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("orders", "Orders", struct {
		F                *web.Form
		Machines, States []web.Option
		Rows             []domain.OrderRow
		Pager            web.Pager
		Export           string
	}{f, machines, orderStates, items, pager, "/orders.csv?" + exportQuery(c, "q", "machine", "status")})
}

func (h *handler) orderCSV(c *web.Ctx) error {
	list, err := h.svc.Orders(orderFilter(queryForm(c, "q", "machine", "status")))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		o := r.Order
		version := ""
		if r.Version.ID != 0 {
			version = strconv.FormatInt(r.Version.No, 10)
		}
		rows = append(rows, []string{o.Number, r.Product.Code, r.Machine.Code, strconv.FormatInt(o.Quantity, 10), strconv.FormatInt(o.Done, 10), web.FormatDate(o.Due),
			strconv.FormatInt(o.Priority, 10), o.Status, version, strconv.Itoa(r.Adjusts), r.Reason, web.FormatDateTime(o.StartedAt), web.FormatDateTime(o.EndedAt)})
	}
	return c.CSV("orders.csv", []string{"Order", "Product", "Machine", "Quantity", "Made", "Due", "Priority", "State", "Approved recipe version", "Temporary values", "Why settings cannot be sent", "Started", "Ended"}, rows)
}

type orderForm struct {
	pairForm
	ID int64
}

func (h *handler) orderForm(f *web.Form, id int64) (orderForm, error) {
	p, err := h.pairForm(f)
	return orderForm{p, id}, err
}

func (h *handler) orderNew(c *web.Ctx) error {
	d, err := h.orderForm(web.NewForm(map[string]string{"priority": "5"}), 0)
	if err != nil {
		return err
	}
	return c.Render("order_form", "Add order", d)
}

func (h *handler) order(c *web.Ctx) (domain.OrderView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.OrderView{}, err
	}
	return h.svc.Order(id)
}

func (h *handler) orderEdit(c *web.Ctx) error {
	v, err := h.order(c)
	if err != nil {
		return err
	}
	o := v.Order
	d, err := h.orderForm(web.NewForm(map[string]string{"number": o.Number, "product_id": web.IDString(o.ProductID), "machine_id": web.IDString(o.MachineID),
		"quantity": strconv.FormatInt(o.Quantity, 10), "due": web.FormatDate(o.Due), "priority": strconv.FormatInt(o.Priority, 10), "note": o.Note}), o.ID)
	if err != nil {
		return err
	}
	return c.Render("order_form", "Edit order "+o.Number, d)
}

func (h *handler) orderSave(c *web.Ctx) error {
	f := c.Form()
	o := domain.Order{
		Number: f.Text("number", "Order number", 40, true), ProductID: f.ID("product_id", "Product", true), MachineID: f.ID("machine_id", "Machine", true),
		Quantity: f.Int("quantity", "Quantity", 1, 1e9, true), Due: f.Date("due", "Due date", true), Priority: f.Int("priority", "Priority", 1, 9, true), Note: f.Text("note", "Note", 500, false),
	}
	title := "Add order"
	if c.R.PathValue("id") != "" {
		v, err := h.order(c)
		if err != nil {
			return err
		}
		o.ID, title = v.Order.ID, "Edit order "+v.Order.Number
	}
	if f.OK() {
		id, err := h.svc.SaveOrder(c.Actor(), o)
		if err == nil {
			return c.Redirect(path("orders", id), "ok", "Order saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.orderForm(f, o.ID)
	if err != nil {
		return err
	}
	return c.RenderInvalid("order_form", title, d)
}

func (h *handler) orderShow(c *web.Ctx) error {
	v, err := h.order(c)
	if err != nil {
		return err
	}
	var params []web.Option
	for _, p := range v.Params {
		params = append(params, web.Option{Value: web.IDString(p.ID), Label: fmt.Sprintf("%s %s (%s)", p.Tag, p.Name, strings.TrimSpace(p.Limits()+" "+p.Unit))})
	}
	return c.Render("order", "Order "+v.Order.Number, struct {
		domain.OrderView
		F       *web.Form
		Choices []web.Option
	}{v, web.NewForm(nil), params})
}

func (h *handler) orderStart(c *web.Ctx) error {
	return act(c, to("orders"), "Order started.", func(id int64, _ *web.Form) error { return h.svc.StartOrder(c.Actor(), id) })
}

func (h *handler) orderStop(c *web.Ctx) error {
	return act(c, to("orders"), "Saved.", func(id int64, f *web.Form) error {
		made := f.Int("made", "Quantity made", 0, 1e9, true)
		how := f.Choice("how", "What happens", []web.Option{{Value: "finish"}, {Value: "interrupt"}}, true)
		note := f.Text("note", "Note", 500, false)
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.StopOrder(c.Actor(), id, made, how == "finish", note)
	})
}

func (h *handler) orderCancel(c *web.Ctx) error {
	return noted(c, "orders", "Order cancelled.", h.svc.CancelOrder)
}

func (h *handler) adjust(c *web.Ctx) error {
	return act(c, to("orders"), "Temporary value saved. It is used by the next download of this order.", func(id int64, f *web.Form) error {
		a := domain.Adjustment{OrderID: id, ParamID: f.ID("param_id", "Parameter", true), Value: f.Text("value", "Value", 60, true), Reason: f.Text("reason", "Reason", 500, true)}
		if !f.OK() {
			return formFault(f)
		}
		return h.svc.Adjust(c.Actor(), a)
	})
}

func (h *handler) adjustRemove(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	order, err := h.svc.RemoveAdjustment(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("orders", order), "ok", "The value of the recipe is used again.")
}
