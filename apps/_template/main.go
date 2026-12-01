// This file is the Wails desktop entry point.
// It must live at the module root so that `wails3 dev` can find it
// and so the //go:embed directive can access frontend/dist.
//
// The web server entry point is in cmd/server/main.go.
package main

import (
	"embed"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := application.New(application.Options{
		Name: "APPNAME",
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			// Closing the window quits the app on macOS too.
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "APPNAME",
		Width:            1024,
		Height:           768,
		BackgroundColour: application.NewRGB(255, 255, 255),
	})

	if err := app.Run(); err != nil {
		panic(err)
	}
}
