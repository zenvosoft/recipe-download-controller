package handlers

import (
	"fmt"

	"zenvosoft.com/recipe-download-controller/internal/domain"
	"zenvosoft.com/recipe-download-controller/internal/platform/auth"
	"zenvosoft.com/recipe-download-controller/internal/platform/web"
)

func (h *handler) registerRecipes(app *web.App) {
	app.Page("GET /recipes", auth.Viewer, h.recipeList)
	app.Page("GET /recipes/new", auth.Supervisor, h.recipeNew)
	app.Page("POST /recipes/new", auth.Supervisor, h.recipeAdd)
	app.Page("GET /recipes/{id}", auth.Viewer, h.recipeShow)
	app.Page("POST /recipes/{id}/version", auth.Supervisor, h.versionAdd)
	app.Page("GET /versions/{id}", auth.Viewer, h.versionShow)
	app.Page("GET /versions/{id}/values.csv", auth.Viewer, h.versionCSV)
	app.Page("GET /versions/{id}/edit", auth.Supervisor, h.versionEdit)
	app.Page("POST /versions/{id}/edit", auth.Supervisor, h.versionSave)
	app.Page("POST /versions/{id}/import", auth.Supervisor, h.versionImport)
	app.Page("POST /versions/{id}/delete", auth.Supervisor, h.versionDelete)
	app.Page("POST /versions/{id}/submit", auth.Supervisor, h.versionSubmit)
	app.Page("POST /versions/{id}/approve", auth.Supervisor, h.versionApprove)
	app.Page("POST /versions/{id}/reject", auth.Supervisor, h.versionReject)
	app.Page("POST /versions/{id}/withdraw", auth.Supervisor, h.versionWithdraw)
}

var recipeStates = []web.Option{{Value: "approved", Label: "With approved version"}, {Value: "none", Label: "Without approved version"}, {Value: "open", Label: "With open version"}}

func (h *handler) recipeList(c *web.Ctx) error {
	f := queryForm(c, "q", "machine", "state")
	machines, err := h.machineOptions(false)
	if err != nil {
		return err
	}
	rows, err := h.svc.Recipes(f.Get("q"), f.ID("machine", "Machine", false), f.Get("state"))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("recipes", "Recipes", struct {
		F                *web.Form
		Machines, States []web.Option
		Rows             []domain.RecipeRow
		Pager            web.Pager
	}{f, machines, recipeStates, items, pager})
}

type pairForm struct {
	F                  *web.Form
	Products, Machines []web.Option
}

func (h *handler) productOptions() ([]web.Option, error) {
	list, err := h.svc.Products("", true)
	out := make([]web.Option, 0, len(list))
	for _, p := range list {
		out = append(out, web.Option{Value: web.IDString(p.ID), Label: p.Label()})
	}
	return out, err
}

func (h *handler) pairForm(f *web.Form) (d pairForm, err error) {
	d.F = f
	if d.Products, err = h.productOptions(); err != nil {
		return d, err
	}
	d.Machines, err = h.machineOptions(true)
	return d, err
}

func (h *handler) recipeNew(c *web.Ctx) error {
	d, err := h.pairForm(queryForm(c, "product_id", "machine_id"))
	if err != nil {
		return err
	}
	return c.Render("recipe_new", "Add recipe", d)
}

func (h *handler) recipeAdd(c *web.Ctx) error {
	f := c.Form()
	product, machine := f.ID("product_id", "Product", true), f.ID("machine_id", "Machine", true)
	if f.OK() {
		id, err := h.svc.AddRecipe(c.Actor(), product, machine)
		if err == nil {
			return c.Redirect(path("recipes", id), "ok", "Recipe added. Start the first version.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.pairForm(f)
	if err != nil {
		return err
	}
	return c.RenderInvalid("recipe_new", "Add recipe", d)
}

func (h *handler) recipeShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Recipe(id)
	if err != nil {
		return err
	}
	return c.Render("recipe", "Recipe "+v.Product.Code+" on "+v.Machine.Code, v)
}

func (h *handler) versionAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	source := f.ID("source", "Copy from", false)
	if !f.OK() {
		return formFault(f)
	}
	next, err := h.svc.AddVersion(c.Actor(), id, source)
	if err != nil {
		return err
	}
	return c.Redirect(path("versions", next)+"/edit", "ok", "Draft started. Enter the values.")
}

func (h *handler) version(c *web.Ctx) (domain.VersionView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.VersionView{}, err
	}
	return h.svc.Version(id)
}

func versionTitle(v domain.VersionView) string {
	return fmt.Sprintf("%s on %s, version %d", v.Product.Code, v.Machine.Code, v.Version.No)
}

func (h *handler) versionShow(c *web.Ctx) error {
	v, err := h.version(c)
	if err != nil {
		return err
	}
	return c.Render("version", versionTitle(v), struct {
		domain.VersionView
		Author bool
	}{v, v.Version.Wrote(c.Actor())})
}

func (h *handler) versionCSV(c *web.Ctx) error {
	v, err := h.version(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(v.Rows))
	for _, r := range v.Rows {
		rows = append(rows, []string{r.Param.Tag, r.Value, r.Param.Unit, r.Param.Name, r.Param.Limits()})
	}
	return c.CSV(fmt.Sprintf("%s-%s-v%d.csv", v.Product.Code, v.Machine.Code, v.Version.No), []string{"tag", "value", "unit", "name", "limits"}, rows)
}

type versionForm struct {
	F *web.Form
	V domain.VersionView
}

func valueField(id int64) string { return fmt.Sprintf("p_%d", id) }

func (h *handler) versionEdit(c *web.Ctx) error {
	v, err := h.version(c)
	if err != nil {
		return err
	}
	if v.Version.Status != domain.Draft {
		return c.Redirect(path("versions", v.Version.ID), "error", "Only a draft can be edited.")
	}
	f := web.NewForm(map[string]string{"note": v.Version.Note})
	for _, r := range v.Rows {
		f.Values.Set(valueField(r.Param.ID), r.Value)
	}
	return c.Render("version_edit", "Edit "+versionTitle(v), versionForm{f, v})
}

func (h *handler) versionSave(c *web.Ctx) error {
	v, err := h.version(c)
	if err != nil {
		return err
	}
	f := c.Form()
	note := f.Text("note", "What changed and why", 500, false)
	raw := map[int64]string{}
	for _, r := range v.Rows {
		name := valueField(r.Param.ID)
		raw[r.Param.ID] = f.Get(name)
		if raw[r.Param.ID] != "" && r.Param.Active {
			if _, problem := r.Param.Clean(raw[r.Param.ID]); problem != "" {
				f.Fail(name, problem)
			}
		}
	}
	if f.OK() {
		err := h.svc.SaveValues(c.Actor(), v.Version.ID, note, raw)
		if err == nil {
			return c.Redirect(path("versions", v.Version.ID), "ok", "Values saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("version_edit", "Edit "+versionTitle(v), versionForm{f, v})
}

func (h *handler) versionImport(c *web.Ctx) error {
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
	if err := h.svc.ImportValues(c.Actor(), id, pairs); err != nil {
		return err
	}
	return c.Redirect(path("versions", id), "ok", fmt.Sprintf("%d values imported.", len(pairs)))
}

func (h *handler) versionDelete(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	recipe, err := h.svc.DeleteDraft(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("recipes", recipe), "ok", "Draft deleted.")
}

func (h *handler) versionSubmit(c *web.Ctx) error {
	return act(c, to("versions"), "Submitted. Another person must approve this version.", func(id int64, _ *web.Form) error { return h.svc.Submit(c.Actor(), id) })
}

func (h *handler) versionApprove(c *web.Ctx) error {
	return noted(c, "versions", "Approved. Orders use this version from now on.", h.svc.Approve)
}

func (h *handler) versionReject(c *web.Ctx) error {
	return noted(c, "versions", "Version rejected.", h.svc.Reject)
}

func (h *handler) versionWithdraw(c *web.Ctx) error {
	return noted(c, "versions", "Approval withdrawn. No order can use this recipe until a new version is approved.", h.svc.Withdraw)
}
