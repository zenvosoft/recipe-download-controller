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

// AddRecipe joins a product and a machine. It has no values yet.
func (s *Service) AddRecipe(actor string, productID, machineID int64) (int64, error) {
	var id int64
	err := s.db.Update(func(tx *store.Tx) error {
		p, err := s.products.Get(tx, productID)
		if err != nil || !p.Active {
			return fault.Invalid("product_id", "Choose a product that is in use.")
		}
		m, err := s.machines.Get(tx, machineID)
		if err != nil || !m.Active {
			return fault.Invalid("machine_id", "Choose a machine that is in use.")
		}
		if _, dup := s.recipe(tx, productID, machineID); dup {
			return fault.Invalid("machine_id", "%s already has a recipe for %s.", m.Code, p.Code)
		}
		r := Recipe{ProductID: productID, MachineID: machineID}
		if err := s.recipes.Insert(tx, &r); err != nil {
			return err
		}
		id = r.ID
		return s.log.Add(tx, actor, "created", "recipe", id, p.Code+" on "+m.Code)
	})
	return id, err
}

func (s *Service) recipe(tx *store.Tx, productID, machineID int64) (Recipe, bool) {
	return s.recipes.First(tx, func(r Recipe) bool { return r.ProductID == productID && r.MachineID == machineID })
}

func (s *Service) versionIn(tx *store.Tx, recipeID int64, states ...string) (Version, bool) {
	return s.versions.First(tx, func(v Version) bool { return v.RecipeID == recipeID && slices.Contains(states, v.Status) })
}

func (s *Service) valueMap(tx *store.Tx, versionID int64) map[int64]string {
	out := map[int64]string{}
	for _, v := range s.values.List(tx, func(v Value) bool { return v.VersionID == versionID }) {
		out[v.ParamID] = v.Value
	}
	return out
}

// RecipeRow is a recipe in a list.
type RecipeRow struct {
	Recipe  Recipe
	Product Product
	Machine Machine
	Current Version // approved, ID zero when none
	Open    Version // draft or submitted, ID zero when none
}

func (s *Service) recipeRow(tx *store.Tx, r Recipe) (row RecipeRow, err error) {
	row.Recipe = r
	if row.Product, err = s.products.Get(tx, r.ProductID); err != nil {
		return row, err
	}
	if row.Machine, err = s.machines.Get(tx, r.MachineID); err != nil {
		return row, err
	}
	row.Current, _ = s.versionIn(tx, r.ID, Approved)
	row.Open, _ = s.versionIn(tx, r.ID, Draft, Submitted)
	return row, nil
}

// Recipes lists recipes by product and machine. state is approved, none, open
// or empty.
func (s *Service) Recipes(search string, machineID int64, state string) ([]RecipeRow, error) {
	search = strings.ToLower(search)
	var out []RecipeRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, r := range s.recipes.List(tx, func(r Recipe) bool { return machineID == 0 || r.MachineID == machineID }) {
			row, err := s.recipeRow(tx, r)
			if err != nil {
				return err
			}
			if !strings.Contains(strings.ToLower(row.Product.Label()), search) || (state == "approved" && row.Current.ID == 0) ||
				(state == "none" && row.Current.ID != 0) || (state == "open" && row.Open.ID == 0) {
				continue
			}
			out = append(out, row)
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b RecipeRow) int {
		return cmp.Or(cmp.Compare(a.Product.Code, b.Product.Code), cmp.Compare(a.Machine.Code, b.Machine.Code))
	})
	return out, err
}

// RecipeView is everything on a recipe page.
type RecipeView struct {
	RecipeRow
	Versions []Version // newest first
	Sources  []Source  // versions of machines of the same type that can be copied
	History  []audit.Entry
}

// Source is a version that can be copied into another recipe.
type Source struct {
	ID    int64
	Label string
}

// Recipe loads a recipe page.
func (s *Service) Recipe(id int64) (RecipeView, error) {
	var v RecipeView
	err := s.db.View(func(tx *store.Tx) error {
		r, err := s.recipes.Get(tx, id)
		if err != nil {
			return err
		}
		if v.RecipeRow, err = s.recipeRow(tx, r); err != nil {
			return err
		}
		v.Versions = s.versions.List(tx, func(x Version) bool { return x.RecipeID == id })
		slices.Reverse(v.Versions)
		for _, x := range v.Versions {
			v.Sources = append(v.Sources, Source{x.ID, fmt.Sprintf("Version %d of this recipe, %s", x.No, x.Status)})
		}
		for _, other := range s.recipes.List(tx, func(o Recipe) bool { return o.ID != id }) {
			row, err := s.recipeRow(tx, other)
			if err != nil {
				return err
			}
			if row.Current.ID != 0 && row.Machine.TypeID == v.Machine.TypeID {
				v.Sources = append(v.Sources, Source{row.Current.ID, fmt.Sprintf("%s on %s, version %d", row.Product.Code, row.Machine.Code, row.Current.No)})
			}
		}
		v.History = s.log.For(tx, "recipe", id)
		return nil
	})
	return v, err
}

// AddVersion starts a draft, with the values of another version when source is
// not zero.
func (s *Service) AddVersion(actor string, recipeID, source int64) (int64, error) {
	var id int64
	err := s.db.Update(func(tx *store.Tx) error {
		r, err := s.recipes.Get(tx, recipeID)
		if err != nil {
			return err
		}
		m, err := s.machines.Get(tx, r.MachineID)
		if err != nil {
			return err
		}
		if v, open := s.versionIn(tx, recipeID, Draft, Submitted); open {
			return fault.Invalid("", "Version %d by %s is still open. Finish or reject it first.", v.No, v.CreatedBy)
		}
		var from map[int64]string
		note := ""
		if source != 0 {
			v, err := s.versions.Get(tx, source)
			if err != nil {
				return fault.Invalid("source", "Choose a version to copy from.")
			}
			sr, err := s.recipes.Get(tx, v.RecipeID)
			if err != nil {
				return err
			}
			sm, err := s.machines.Get(tx, sr.MachineID)
			if err != nil {
				return err
			}
			if sm.TypeID != m.TypeID {
				return fault.Invalid("source", "%s is a machine of another type.", sm.Code)
			}
			from = s.valueMap(tx, source)
			if v.RecipeID != recipeID {
				note = fmt.Sprintf("copied from %s, version %d", sm.Code, v.No)
			} else {
				note = fmt.Sprintf("copied from version %d", v.No)
			}
		}
		v := Version{RecipeID: recipeID, Status: Draft, CreatedBy: actor, No: 1}
		for _, x := range s.versions.List(tx, func(x Version) bool { return x.RecipeID == recipeID }) {
			v.No = max(v.No, x.No+1)
		}
		if err := s.versions.Insert(tx, &v); err != nil {
			return err
		}
		id = v.ID
		for _, p := range s.activeParams(tx, m.TypeID) {
			if val, ok := from[p.ID]; ok {
				if err := s.values.Insert(tx, &Value{VersionID: id, ParamID: p.ID, Value: val}); err != nil {
					return err
				}
			}
		}
		return s.logVersion(tx, actor, "started", v, note)
	})
	return id, err
}

func (s *Service) logVersion(tx *store.Tx, actor, action string, v Version, detail string) error {
	return s.log.Add(tx, actor, action, "recipe", v.RecipeID, strings.TrimRight(fmt.Sprintf("version %d: %s", v.No, detail), ": "))
}

func (s *Service) versionState(tx *store.Tx, id int64, status string) (Version, error) {
	v, err := s.versions.Get(tx, id)
	if err == nil && v.Status != status {
		err = fault.Invalid("", "Version %d is %s, so this is not possible.", v.No, v.Status)
	}
	return v, err
}

func (s *Service) versionParams(tx *store.Tx, v Version) ([]Param, error) {
	r, err := s.recipes.Get(tx, v.RecipeID)
	if err != nil {
		return nil, err
	}
	m, err := s.machines.Get(tx, r.MachineID)
	if err != nil {
		return nil, err
	}
	return s.activeParams(tx, m.TypeID), nil
}

// SaveValues replaces the values of a draft. Empty values are permitted until
// the draft is submitted. The keys of raw are parameter IDs.
func (s *Service) SaveValues(actor string, id int64, note string, raw map[int64]string) error {
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Draft)
		if err != nil {
			return err
		}
		params, err := s.versionParams(tx, v)
		if err != nil {
			return err
		}
		old := s.valueMap(tx, id)
		clean := map[int64]string{}
		var problems, changes []string
		for _, p := range params {
			text := strings.TrimSpace(raw[p.ID])
			if text != "" {
				val, problem := p.Clean(text)
				if problem != "" {
					problems = append(problems, problem)
					continue
				}
				clean[p.ID] = val
			}
			if clean[p.ID] != old[p.ID] {
				changes = append(changes, fmt.Sprintf("%s %s -> %s", p.Tag, dash(show(p.Kind, old[p.ID])), dash(show(p.Kind, clean[p.ID]))))
			}
		}
		if len(problems) > 0 {
			return fault.Invalid("", "%s", strings.Join(problems, " "))
		}
		if len(changes) == 0 && note == v.Note {
			return nil
		}
		for _, x := range s.values.List(tx, func(x Value) bool { return x.VersionID == id }) {
			if err := s.values.Delete(tx, x.ID); err != nil {
				return err
			}
		}
		for _, p := range params {
			if val, ok := clean[p.ID]; ok {
				if err := s.values.Insert(tx, &Value{VersionID: id, ParamID: p.ID, Value: val}); err != nil {
					return err
				}
			}
		}
		if !v.Wrote(actor) {
			v.Editors = append(slices.Clone(v.Editors), actor)
		}
		v.Note = note
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		return s.logVersion(tx, actor, "changed", v, strings.Join(changes, ", "))
	})
}

func dash(s string) string {
	if s == "" {
		return "empty"
	}
	return s
}

// ImportValues reads tag and value pairs into a draft. Tags that are not in the
// file keep their value.
func (s *Service) ImportValues(actor string, id int64, pairs []Pair) error {
	var raw map[int64]string
	var note string
	err := s.db.View(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Draft)
		if err != nil {
			return err
		}
		params, err := s.versionParams(tx, v)
		if err != nil {
			return err
		}
		raw, note = s.valueMap(tx, id), v.Note
		var unknown []string
		for _, pair := range pairs {
			i := slices.IndexFunc(params, func(p Param) bool { return same(p.Tag, pair.Tag) })
			if i < 0 {
				unknown = append(unknown, pair.Tag)
				continue
			}
			raw[params[i].ID] = pair.Value
		}
		if len(unknown) > 0 {
			return fault.Invalid("file", "This machine type has no tag %s. Nothing was imported.", strings.Join(unknown, ", "))
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.SaveValues(actor, id, note, raw)
}

// DeleteDraft removes a draft and returns the recipe.
func (s *Service) DeleteDraft(actor string, id int64) (int64, error) {
	var recipeID int64
	err := s.db.Update(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Draft)
		if err != nil {
			return err
		}
		recipeID = v.RecipeID
		for _, x := range s.values.List(tx, func(x Value) bool { return x.VersionID == id }) {
			if err := s.values.Delete(tx, x.ID); err != nil {
				return err
			}
		}
		if err := s.versions.Delete(tx, id); err != nil {
			return err
		}
		return s.logVersion(tx, actor, "deleted draft", v, "")
	})
	return recipeID, err
}

// problems lists what is wrong with a version under the present limits.
func (s *Service) problems(tx *store.Tx, v Version) ([]string, error) {
	params, err := s.versionParams(tx, v)
	if err != nil {
		return nil, err
	}
	vals := s.valueMap(tx, v.ID)
	var out []string
	if len(params) == 0 {
		out = append(out, "The machine type has no parameters.")
	}
	for _, p := range params {
		if _, problem := p.Clean(vals[p.ID]); problem != "" {
			out = append(out, problem)
		}
	}
	return out, nil
}

// Submit freezes a draft for approval.
func (s *Service) Submit(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Draft)
		if err != nil {
			return err
		}
		list, err := s.problems(tx, v)
		if err != nil {
			return err
		}
		if len(list) > 0 {
			return fault.Invalid("", "%s", strings.Join(list, " "))
		}
		if v.Note == "" {
			return fault.Invalid("", "Write what changed and why before you submit.")
		}
		v.Status, v.SubmittedBy, v.SubmittedAt = Submitted, actor, time.Now().UTC()
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		return s.logVersion(tx, actor, "submitted", v, "")
	})
}

// Approve releases a version and supersedes the one before.
func (s *Service) Approve(actor string, id int64, note string) error {
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Submitted)
		if err != nil {
			return err
		}
		if v.Wrote(actor) {
			return fault.Denied("You wrote, changed or submitted this version, so another person must approve it.")
		}
		list, err := s.problems(tx, v)
		if err != nil {
			return err
		}
		if len(list) > 0 {
			return fault.Invalid("", "Parameters changed since the version was submitted. Reject it. %s", strings.Join(list, " "))
		}
		if old, ok := s.versionIn(tx, v.RecipeID, Approved); ok {
			old.Status = Superseded
			if err := s.versions.Update(tx, &old); err != nil {
				return err
			}
		}
		v.Status, v.DecidedBy, v.DecidedAt, v.DecisionNote = Approved, actor, time.Now().UTC(), note
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		return s.logVersion(tx, actor, "approved", v, note)
	})
}

// Reject refuses a submitted version. The author may take it back this way.
func (s *Service) Reject(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write why the version is rejected.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Submitted)
		if err != nil {
			return err
		}
		v.Status, v.DecidedBy, v.DecidedAt, v.DecisionNote = Rejected, actor, time.Now().UTC(), note
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		return s.logVersion(tx, actor, "rejected", v, note)
	})
}

// Withdraw takes back an approval, so that no order can use the recipe.
func (s *Service) Withdraw(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write why the approval is withdrawn.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.versionState(tx, id, Approved)
		if err != nil {
			return err
		}
		v.Status, v.EndNote = Withdrawn, actor+": "+note
		if err := s.versions.Update(tx, &v); err != nil {
			return err
		}
		return s.logVersion(tx, actor, "withdrew", v, note)
	})
}

// ValueRow is a parameter with its value now and before.
type ValueRow struct {
	Param    Param
	Value    string
	Before   string
	Problem  string
	Changed  bool
	HadValue bool
}

// VersionView is everything on a version page.
type VersionView struct {
	RecipeRow
	Version  Version
	Before   Version // the approved or last approved version with a lower number
	Rows     []ValueRow
	Problems []string
	Used     int // downloads with this version
}

// Version loads a version page.
func (s *Service) Version(id int64) (VersionView, error) {
	var v VersionView
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Version, err = s.versions.Get(tx, id); err != nil {
			return err
		}
		r, err := s.recipes.Get(tx, v.Version.RecipeID)
		if err != nil {
			return err
		}
		if v.RecipeRow, err = s.recipeRow(tx, r); err != nil {
			return err
		}
		for _, x := range s.versions.List(tx, func(x Version) bool { return x.RecipeID == r.ID && x.No < v.Version.No }) {
			if x.Status == Approved || x.Status == Superseded || x.Status == Withdrawn {
				v.Before = x
			}
		}
		now, before := s.valueMap(tx, id), s.valueMap(tx, v.Before.ID)
		for _, p := range s.sortedParams(tx, func(p Param) bool { return p.TypeID == v.Machine.TypeID }) {
			val, has := now[p.ID]
			if !p.Active && !has {
				continue
			}
			row := ValueRow{Param: p, Value: show(p.Kind, val), Before: show(p.Kind, before[p.ID]), HadValue: v.Before.ID != 0}
			row.Changed = row.HadValue && val != before[p.ID]
			if p.Active {
				_, row.Problem = p.Clean(val)
			}
			if row.Problem != "" {
				v.Problems = append(v.Problems, row.Problem)
			}
			v.Rows = append(v.Rows, row)
		}
		v.Used = s.downloads.Count(tx, func(d Download) bool { return d.VersionID == id })
		return nil
	})
	return v, err
}
