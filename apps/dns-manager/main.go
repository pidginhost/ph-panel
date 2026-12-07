// This file is the Wails desktop entry point.
// It must live at the module root so that `wails3 dev` can find it
// and so the //go:embed directive can access frontend/dist.
//
// The web server entry point is in cmd/server/main.go.
package main

import (
	"embed"
	"log"
	"os"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/desktop"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	// `wails3 dev` points the app at the Vite dev server through this variable.
	devMode := os.Getenv("PHPANEL_DEV") == "1" ||
		os.Getenv("FRONTEND_DEVSERVER_URL") != ""

	logService := desktop.NewLogService(devMode)
	dnsService := desktop.NewDNSService()
	dnsService.SetLogService(logService)
	prefService := desktop.NewPreferenceService()
	connService := desktop.NewConnectionService()

	app := application.New(application.Options{
		// Name and Description fill the macOS About box.
		Name:        "PH Panel DNS Manager",
		Description: "A modern DNS zone manager for hosting panels",
		Services: []application.Service{
			application.NewService(logService),
			application.NewService(dnsService),
			application.NewService(prefService),
			application.NewService(connService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			// Closing the window quits the app on macOS too.
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "PH Panel DNS Manager",
		Width:            1400,
		Height:           900,
		MinWidth:         1000,
		MinHeight:        700,
		BackgroundColour: application.NewRGB(255, 255, 255),
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInset,
		},
	})

	if devMode {
		logService.Info("Dev mode enabled — log panel available")
	}

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
