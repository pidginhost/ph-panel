module github.com/pidginhost/ph-panel/apps/APPNAME

go 1.27.0

require (
	github.com/pidginhost/ph-panel/pkg/appsdk v0.0.0
	github.com/wailsapp/wails/v3 v3.1.0
)

replace github.com/pidginhost/ph-panel/pkg/appsdk => ../../pkg/appsdk
