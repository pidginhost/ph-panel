package desktop

import "github.com/wailsapp/wails/v3/pkg/application"

// FilesDropped is the payload of the "files:dropped" event: the paths of OS
// files dropped on the window and the folder they were dropped on. Target is
// empty when the drop target is not a folder, which means the current one.
type FilesDropped struct {
	Paths  []string `json:"paths"`
	Target string   `json:"target"`
}

// NewFilesDropped reads the folder from the data-drop-path attribute of the
// drop target that the Wails runtime resolved.
func NewFilesDropped(paths []string, target *application.DropTargetDetails) FilesDropped {
	drop := FilesDropped{Paths: paths}
	if target != nil {
		drop.Target = target.Attributes["data-drop-path"]
	}
	return drop
}
