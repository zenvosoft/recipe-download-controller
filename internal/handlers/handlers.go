// Package handlers connects HTTP routes to the recipe service.
package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/recipe-download-controller/internal/domain"
	"zenvosoft.com/recipe-download-controller/internal/platform/auth"
	"zenvosoft.com/recipe-download-controller/internal/platform/fault"
	"zenvosoft.com/recipe-download-controller/internal/platform/web"
)

type handler struct{ svc *domain.Service }

// Register adds every route and the watch over the time limits.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.overview)

	app.Page("GET /machines", auth.Viewer, h.machineList)
	app.Page("GET /machines/new", auth.Supervisor, h.machineNew)
	app.Page("POST /machines/new", auth.Supervisor, h.machineSave)
	app.Page("GET /machines/{id}", auth.Viewer, h.station)
	app.Page("GET /machines/{id}/edit", auth.Supervisor, h.machineEdit)
	app.Page("POST /machines/{id}/edit", auth.Supervisor, h.machineSave)
	app.Page("POST /machines/{id}/send", auth.Operator, h.send)
	app.Page("GET /machines/{id}/check", auth.Operator, h.checkForm)
	app.Page("POST /machines/{id}/check", auth.Operator, h.check)

	app.Page("GET /orders", auth.Viewer, h.orderList)
	app.Page("GET /orders.csv", auth.Viewer, h.orderCSV)
	app.Page("GET /orders/new", auth.Supervisor, h.orderNew)
	app.Page("POST /orders/new", auth.Supervisor, h.orderSave)
	app.Page("GET /orders/{id}", auth.Viewer, h.orderShow)
	app.Page("GET /orders/{id}/edit", auth.Supervisor, h.orderEdit)
	app.Page("POST /orders/{id}/edit", auth.Supervisor, h.orderSave)
	app.Page("POST /orders/{id}/start", auth.Operator, h.orderStart)
	app.Page("POST /orders/{id}/stop", auth.Operator, h.orderStop)
	app.Page("POST /orders/{id}/cancel", auth.Supervisor, h.orderCancel)
	app.Page("POST /orders/{id}/adjust", auth.Supervisor, h.adjust)
	app.Page("POST /adjustments/{id}/remove", auth.Supervisor, h.adjustRemove)

	app.Page("GET /downloads", auth.Viewer, h.downloadList)
	app.Page("GET /downloads.csv", auth.Viewer, h.downloadCSV)
	app.Page("GET /downloads/{id}", auth.Viewer, h.downloadShow)
	app.Page("GET /downloads/{id}/sheet", auth.Viewer, h.sheet)
	app.Page("GET /downloads/{id}/values.csv", auth.Viewer, h.valuesCSV)
	app.Page("POST /downloads/{id}/result", auth.Operator, h.result)
	app.Page("POST /downloads/{id}/file", auth.Operator, h.resultFile)
	app.Page("POST /downloads/{id}/cancel", auth.Operator, h.downloadCancel)
	app.Page("POST /downloads/{id}/accept", auth.Supervisor, h.accept)

	h.registerRecipes(app)
	h.registerMaster(app)
	h.registerAPI(app)

	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /settings", auth.Supervisor, h.settingsForm)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	app.OnStart(func(ctx context.Context) error {
		if err := svc.Recover(); err != nil {
			return err
		}
		go func() {
			tick := time.NewTicker(10 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-tick.C:
					if err := svc.Expire(now); err != nil {
						slog.Error("check time limits", "error", err)
					}
				}
			}
		}()
		return nil
	})
}

func path(kind string, id int64) string { return fmt.Sprintf("/%s/%d", kind, id) }

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	slices.Sort(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func queryForm(c *web.Ctx, names ...string) *web.Form {
	values := make(map[string]string, len(names))
	for _, n := range names {
		values[n] = c.Query(n)
	}
	return web.NewForm(values)
}

func exportQuery(c *web.Ctx, names ...string) string {
	q := url.Values{}
	for _, n := range names {
		q.Set(n, c.Query(n))
	}
	return q.Encode()
}

// period reads the dates of a filter. Both days are included and the returned
// end is exclusive.
func period(f *web.Form, days int) (from, to time.Time) {
	from, to = f.Date("from", "From", false), f.Date("to", "To", false)
	if to.IsZero() {
		now := time.Now()
		to = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, 1-days)
	}
	if to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
		to = from
	}
	f.Values.Set("from", web.FormatDate(from))
	f.Values.Set("to", web.FormatDate(to))
	return from, to.AddDate(0, 0, 1)
}

// act runs an action on the record in the path and goes to a page.
func act(c *web.Ctx, back func(id int64) string, message string, do func(id int64, f *web.Form) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := do(id, c.Form()); err != nil {
		return err
	}
	return c.Redirect(back(id), "ok", message)
}

func to(kind string) func(int64) string { return func(id int64) string { return path(kind, id) } }

// noted runs an action that takes one text.
func noted(c *web.Ctx, kind, message string, do func(actor string, id int64, note string) error) error {
	return act(c, to(kind), message, func(id int64, f *web.Form) error {
		note := f.Text("note", "Text", 500, false)
		if !f.OK() {
			return formFault(f)
		}
		return do(c.Actor(), id, note)
	})
}

func (h *handler) overview(c *web.Ctx) error {
	v, err := h.svc.Overview()
	if err != nil {
		return err
	}
	return c.Render("dashboard", "Overview", v)
}

func (h *handler) station(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Station(id)
	if err != nil {
		return err
	}
	return c.Render("machine", v.Machine.Label(), v)
}

func (h *handler) send(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	download, err := h.svc.Request(c.Actor(), id, c.Form().Get("order"))
	if err != nil {
		return err
	}
	m, err := h.svc.Machine(id)
	if err != nil {
		return err
	}
	if m.Method == domain.ByModbus {
		if err := h.svc.Transmit(c.Actor(), download); err != nil {
			return err
		}
	}
	return c.Redirect(path("downloads", download), "", "")
}

func (h *handler) checkForm(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Station(id)
	if err != nil {
		return err
	}
	return c.Render("check", "Check "+v.Machine.Code, v)
}

// typed collects the values of a page with one field for each line. The field
// name is v_ and the ID of the parameter.
func typed(f *web.Form, lines []domain.Line) map[string]string {
	out := map[string]string{}
	for _, l := range lines {
		if v := f.Get("v_" + web.IDString(l.ParamID)); v != "" {
			out[l.Tag] = v
		}
	}
	return out
}

// check compares the machine with its last download. The values come from the
// form, or over Modbus when the button Read back now was pressed.
func (h *handler) check(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	var k domain.Check
	if f := c.Form(); f.Get("source") == domain.ByModbus {
		k, err = h.svc.ReadBack(c.Actor(), id)
	} else {
		var v domain.Station
		if v, err = h.svc.Station(id); err != nil {
			return err
		}
		k, err = h.svc.CheckMachine(c.Actor(), "typed", id, typed(f, v.Load.Lines))
	}
	if err != nil {
		return err
	}
	text := ""
	if k.Different == 0 { // the page itself shows differences
		text = fmt.Sprintf("%d values compared, no difference.", k.Compared)
	}
	return c.Redirect(path("machines", id), "ok", text)
}

func (h *handler) download(c *web.Ctx) (domain.DownloadView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.DownloadView{}, err
	}
	return h.svc.Download(id)
}

func (h *handler) downloadShow(c *web.Ctx) error {
	v, err := h.download(c)
	if err != nil {
		return err
	}
	return c.Render("download", fmt.Sprintf("Download %d", v.Download.ID), v)
}

func (h *handler) sheet(c *web.Ctx) error {
	v, err := h.download(c)
	if err != nil {
		return err
	}
	return c.Render("sheet", "Setting sheet "+v.Order.Number, v)
}

func (h *handler) valuesCSV(c *web.Ctx) error {
	v, err := h.download(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(v.Lines))
	for _, l := range v.Lines {
		rows = append(rows, []string{l.Tag, l.Target, l.Unit, l.Name, l.Actual, l.State})
	}
	return c.CSV(fmt.Sprintf("download-%d.csv", v.Download.ID), []string{"tag", "value", "unit", "name", "actual", "state"}, rows)
}

func (h *handler) finishResult(c *web.Ctx, id int64, actuals map[string]string) error {
	if err := h.svc.Result(c.Actor(), id, actuals); err != nil {
		return err
	}
	return c.Redirect(path("downloads", id), "", "") // the page shows the result
}

func (h *handler) result(c *web.Ctx) error {
	v, err := h.download(c)
	if err != nil {
		return err
	}
	return h.finishResult(c, v.Download.ID, typed(c.Form(), v.Lines))
}

// fileOrText takes an uploaded file, or the pasted text when there is no file.
func fileOrText(c *web.Ctx) ([]byte, error) {
	data, err := c.Upload("file")
	if err == nil && len(data) > 0 {
		return data, nil
	}
	if _, isFault := fault.As(err); err != nil && !isFault {
		return nil, err
	}
	return []byte(c.R.PostForm.Get("text")), nil
}

func (h *handler) resultFile(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	data, err := fileOrText(c)
	if err != nil {
		return err
	}
	pairs, err := domain.ParsePairs(data)
	if err != nil {
		return err
	}
	actuals := map[string]string{}
	for _, p := range pairs {
		actuals[p.Tag] = p.Value
	}
	return h.finishResult(c, id, actuals)
}

func (h *handler) downloadCancel(c *web.Ctx) error {
	return act(c, to("downloads"), "Download cancelled.", func(id int64, _ *web.Form) error { return h.svc.CancelDownload(c.Actor(), id) })
}

func (h *handler) accept(c *web.Ctx) error {
	return noted(c, "downloads", "Differences accepted. The order can start.", h.svc.Accept)
}

var downloadStates = []web.Option{
	{Value: domain.Verified, Label: "Verified"}, {Value: domain.Accepted, Label: "Accepted with differences"},
	{Value: domain.Mismatch, Label: "Values differ"}, {Value: domain.Failed, Label: "Failed"}, {Value: domain.Expired, Label: "No answer in time"},
	{Value: domain.Queued, Label: "Waiting for the gateway"}, {Value: domain.Sending, Label: "Being sent or typed"}, {Value: domain.Cancelled, Label: "Cancelled"},
}

type downloadData struct {
	F        *web.Form
	Machines []web.Option
	States   []web.Option
	Rows     []domain.DownloadRow
	Pager    web.Pager
	Export   string
}

func (h *handler) machineOptions(activeOnly bool) ([]web.Option, error) {
	list, err := h.svc.Machines(activeOnly)
	out := make([]web.Option, 0, len(list))
	for _, m := range list {
		out = append(out, web.Option{Value: web.IDString(m.ID), Label: m.Label()})
	}
	return out, err
}

func (h *handler) downloadRows(c *web.Ctx) (downloadData, error) {
	f := queryForm(c, "from", "to", "machine", "status", "q")
	d := downloadData{F: f, States: downloadStates, Export: "/downloads.csv?" + exportQuery(c, "from", "to", "machine", "status", "q")}
	var err error
	if d.Machines, err = h.machineOptions(false); err != nil {
		return d, err
	}
	var filter domain.DownloadFilter
	filter.From, filter.To = period(f, 30)
	filter.MachineID = f.ID("machine", "Machine", false)
	filter.Status = f.Choice("status", "State", downloadStates, false)
	filter.Search = f.Get("q")
	d.Rows, err = h.svc.Downloads(filter)
	return d, err
}

func (h *handler) downloadList(c *web.Ctx) error {
	d, err := h.downloadRows(c)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, d.Rows, 50)
	return c.Render("downloads", "Downloads", d)
}

func (h *handler) downloadCSV(c *web.Ctx) error {
	d, err := h.downloadRows(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(d.Rows))
	for _, r := range d.Rows {
		x := r.Download
		rows = append(rows, []string{strconv.FormatInt(x.ID, 10), web.FormatDateTime(x.CreatedAt), r.Machine.Code, r.Order.Number, r.Product.Code, strconv.FormatInt(r.Version.No, 10),
			x.Method, x.Status, x.FirstResult, strconv.FormatInt(x.Results, 10), strconv.Itoa(int(x.Took().Seconds())), x.RequestedBy, x.Message})
	}
	return c.CSV("downloads.csv", []string{"Download", "Requested", "Machine", "Order", "Product", "Recipe version", "Method", "State", "First result", "Results", "Seconds", "Requested by", "Message"}, rows)
}

func points(list []domain.Count) []web.Point {
	out := make([]web.Point, 0, len(list))
	for _, c := range list {
		out = append(out, web.Point{Label: c.Label, Value: float64(c.N)})
	}
	return out
}

func (h *handler) reports(c *web.Ctx) error {
	f := queryForm(c, "from", "to")
	from, until := period(f, 30)
	r, err := h.svc.Report(from, until)
	if err != nil {
		return err
	}
	return c.Render("reports", "Reports", struct {
		F                         *web.Form
		R                         domain.Report
		Rate                      float64
		Refused, Params, Adjusted []web.Point
	}{f, r, math.Round(r.FirstRate()*10) / 10, points(r.Refused), points(r.Params), points(r.Adjusted)})
}

func (h *handler) settingsForm(c *web.Ctx) error {
	v, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Time limits", web.NewForm(map[string]string{"pickup": strconv.FormatInt(v.PickupMinutes, 10), "result": strconv.FormatInt(v.ResultMinutes, 10)}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{PickupMinutes: f.Int("pickup", "Time to fetch", 1, 1440, true), ResultMinutes: f.Int("result", "Time to answer", 1, 1440, true)}
	if !f.OK() {
		return c.RenderInvalid("settings", "Time limits", f)
	}
	if err := h.svc.SaveSettings(c.Actor(), v); err != nil {
		return err
	}
	return c.Redirect("/settings", "ok", "Time limits saved.")
}
