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
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/pidginhost/ph-panel/apps/file-manager/internal/desktop"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed cmd/desktop/icons/macos/icon_512x512.png
var appIcon []byte

func main() {
	// Dev mode is active when running via `wails3 dev` or PHPANEL_DEV=1.
	// `wails3 dev` points the app at the Vite dev server through this variable.
	devMode := os.Getenv("PHPANEL_DEV") == "1" ||
		os.Getenv("FRONTEND_DEVSERVER_URL") != ""

	logService := desktop.NewLogService(devMode)
	fileService := desktop.NewFileService()
	fileService.SetLogService(logService)
	prefService := desktop.NewPreferenceService()
	connService := desktop.NewConnectionService()

	app := application.New(application.Options{
		// Name, Description and Icon fill the macOS About box.
		Name:        "PH Panel File Manager",
		Description: "A modern file manager for hosting panels",
		Icon:        appIcon,
		Services: []application.Service{
			application.NewService(logService),
			application.NewService(fileService),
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

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "PH Panel File Manager",
		Width:            1280,
		Height:           800,
		MinWidth:         900,
		MinHeight:        600,
		BackgroundColour: application.NewRGB(255, 255, 255),
		EnableFileDrop:   true,
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInset,
		},
	})

	// The runtime resolves the drop target in the page; pass the dropped
	// paths and the target folder back to the frontend, which imports them.
	window.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		drop := event.Context()
		app.Event.Emit("files:dropped", desktop.NewFilesDropped(drop.DroppedFiles(), drop.DropTargetDetails()))
	})

	if devMode {
		logService.Info("Dev mode enabled — log panel available")
	}

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
