// Command recipe-download-controller sends the approved settings for an order
// to a machine and checks that they arrived.
package main

import (
	"log"

	"zenvosoft.com/recipe-download-controller/internal/domain"
	"zenvosoft.com/recipe-download-controller/internal/handlers"
	"zenvosoft.com/recipe-download-controller/internal/platform/auth"
	"zenvosoft.com/recipe-download-controller/internal/platform/web"
	"zenvosoft.com/recipe-download-controller/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Recipe Download Controller",
		Tagline: "Send the correct settings to a machine per order",
		Accent:  "#0e7490",
		Port:    8037,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Machine operator",
			auth.Supervisor: "Process engineer",
		},
		Nav: []web.NavItem{
			{Label: "Overview", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Machines", Path: "/machines", Role: auth.Viewer},
			{Label: "Orders", Path: "/orders", Role: auth.Viewer},
			{Label: "Recipes", Path: "/recipes", Role: auth.Viewer},
			{Label: "Downloads", Path: "/downloads", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Products", Path: "/products", Role: auth.Viewer},
			{Label: "Machine types", Path: "/types", Role: auth.Viewer},
			{Label: "Time limits", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
