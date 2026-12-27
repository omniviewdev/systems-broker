//go:build darwin

package portable

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"strings"
	"structs"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/omniviewdev/systems-broker/internal/processicon"
)

const (
	darwinAppHintLimit = 256
	darwinIconStride   = processicon.MaxDimension * 4

	darwinIconBitsPerComponent = 8

	// Public AppKit and CoreGraphics constants.
	darwinAppRegular        = 0
	darwinAppAccessory      = 1
	darwinAlphaLastRGBA     = 1 | 4<<12 // kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big
	darwinInterpolationHigh = 3
)

// CGRect uses CGFloat (double) for all four fields on supported Darwin ABIs.
type darwinIconRect struct {
	_                   structs.HostLayout
	X, Y, Width, Height float64
}

type darwinAppIconAPI struct {
	workspaceClass, appClass, poolClass, graphicsClass, colorSpaceClass objc.ID

	alloc, init, drain                                                  objc.SEL
	sharedWorkspace, runningApplications, count, objectAtIndex          objc.SEL
	applicationWithPID, processIdentifier, activationPolicy, terminated objc.SEL
	bundleURL, executableURL, isFileURL, urlPath, icon                  objc.SEL
	graphicsContext, saveState, restoreState, setContext, interpolation objc.SEL
	sRGBColorSpace, cgColorSpace, drawInRect                            objc.SEL

	messagePID   func(objc.ID, objc.SEL) int32
	messageBool  func(objc.ID, objc.SEL) bool
	messagePath  func(objc.ID, objc.SEL, *byte, uintptr) bool
	messageDraw  func(objc.ID, objc.SEL, darwinIconRect)
	createBitmap func(unsafe.Pointer, uintptr, uintptr, uintptr, uintptr, objc.ID, uint32) uintptr
	bitmapData   func(uintptr) *byte
	release      func(uintptr)

	drawMu sync.Mutex
}

//nolint:gochecknoglobals // Native symbols and their libraries live for the process lifetime.
var loadDarwinAppIcons = sync.OnceValues(newDarwinAppIcons)

func newDarwinAppIcons() (*darwinAppIconAPI, error) {
	const frameworks = "/System/Library/Frameworks/"
	const flags = purego.RTLD_NOW | purego.RTLD_LOCAL
	appKit, err := purego.Dlopen(frameworks+"AppKit.framework/AppKit", flags)
	if err != nil {
		return nil, fmt.Errorf("load AppKit: %w", err)
	}
	cg, err := purego.Dlopen(frameworks+"CoreGraphics.framework/CoreGraphics", flags)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("load CoreGraphics: %w", err), purego.Dlclose(appKit))
	}
	api, err := bindDarwinAppIcons(cg)
	if err != nil {
		return nil, errors.Join(err, purego.Dlclose(cg), purego.Dlclose(appKit))
	}
	return api, nil
}

func bindDarwinAppIcons(cg uintptr) (*darwinAppIconAPI, error) {
	api := &darwinAppIconAPI{
		workspaceClass:      objc.ID(objc.GetClass("NSWorkspace")),
		appClass:            objc.ID(objc.GetClass("NSRunningApplication")),
		poolClass:           objc.ID(objc.GetClass("NSAutoreleasePool")),
		graphicsClass:       objc.ID(objc.GetClass("NSGraphicsContext")),
		colorSpaceClass:     objc.ID(objc.GetClass("NSColorSpace")),
		alloc:               objc.RegisterName("alloc"),
		init:                objc.RegisterName("init"),
		drain:               objc.RegisterName("drain"),
		sharedWorkspace:     objc.RegisterName("sharedWorkspace"),
		runningApplications: objc.RegisterName("runningApplications"),
		count:               objc.RegisterName("count"),
		objectAtIndex:       objc.RegisterName("objectAtIndex:"),
		applicationWithPID:  objc.RegisterName("runningApplicationWithProcessIdentifier:"),
		processIdentifier:   objc.RegisterName("processIdentifier"),
		activationPolicy:    objc.RegisterName("activationPolicy"),
		terminated:          objc.RegisterName("isTerminated"),
		bundleURL:           objc.RegisterName("bundleURL"),
		executableURL:       objc.RegisterName("executableURL"),
		isFileURL:           objc.RegisterName("isFileURL"),
		urlPath:             objc.RegisterName("getFileSystemRepresentation:maxLength:"),
		icon:                objc.RegisterName("icon"),
		graphicsContext:     objc.RegisterName("graphicsContextWithCGContext:flipped:"),
		saveState:           objc.RegisterName("saveGraphicsState"),
		restoreState:        objc.RegisterName("restoreGraphicsState"),
		setContext:          objc.RegisterName("setCurrentContext:"),
		interpolation:       objc.RegisterName("setImageInterpolation:"),
		sRGBColorSpace:      objc.RegisterName("sRGBColorSpace"),
		cgColorSpace:        objc.RegisterName("CGColorSpace"),
		drawInRect:          objc.RegisterName("drawInRect:"),
	}
	if api.appClass == 0 || api.workspaceClass == 0 || api.poolClass == 0 ||
		api.graphicsClass == 0 || api.colorSpaceClass == 0 {
		return nil, errors.New("native application icon classes unavailable")
	}
	message, err := purego.Dlsym(purego.RTLD_DEFAULT, "objc_msgSend")
	if err != nil {
		return nil, fmt.Errorf("bind native application messages: %w", err)
	}
	purego.RegisterFunc(&api.messagePID, message)
	purego.RegisterFunc(&api.messageBool, message)
	purego.RegisterFunc(&api.messagePath, message)
	purego.RegisterFunc(&api.messageDraw, message)
	for _, binding := range [...]struct {
		name string
		fn   any
	}{
		{"CGBitmapContextCreate", &api.createBitmap},
		{"CGBitmapContextGetData", &api.bitmapData},
		{"CGContextRelease", &api.release},
	} {
		address, bindErr := purego.Dlsym(cg, binding.name)
		if bindErr != nil {
			return nil, fmt.Errorf("bind %s: %w", binding.name, bindErr)
		}
		purego.RegisterFunc(binding.fn, address)
	}
	return api, nil
}

func (api *darwinAppIconAPI) pool() objc.ID {
	return api.poolClass.Send(api.alloc).Send(api.init)
}

// darwinAppPIDHints only prioritizes work. NSWorkspace can report stale state
// without a main run loop. Neither missing nor present hints prove membership.
func darwinAppPIDHints() []int32 {
	api, err := loadDarwinAppIcons()
	if err != nil {
		return nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer api.pool().Send(api.drain)
	apps := api.workspaceClass.Send(api.sharedWorkspace).Send(api.runningApplications)
	limit := min(uintptr(apps.Send(api.count)), darwinAppHintLimit)
	pids := make([]int32, 0, limit)
	for i := range limit {
		app := apps.Send(api.objectAtIndex, i)
		if app != 0 && api.guiApplication(app) {
			if pid := api.messagePID(app, api.processIdentifier); pid > 0 {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

func (api *darwinAppIconAPI) guiApplication(app objc.ID) bool {
	policy := app.Send(api.activationPolicy)
	return (policy == darwinAppRegular || policy == darwinAppAccessory) && !api.messageBool(app, api.terminated)
}

// lookupDarwinAppIcon requires the exact, source-only libproc path of the same
// process lifetime. Never follow a supplied path to find art: only a running
// GUI app registered for this PID and executable can supply an icon. Cached
// art skips drawing, not verification of application membership.
func lookupDarwinAppIcon(pid int32, executable string, cachedPNG []byte) ([]byte, bool) {
	if pid <= 0 || !strings.HasPrefix(executable, "/") || len(executable) >= darwinProcessPathSize {
		return nil, false
	}
	api, err := loadDarwinAppIcons()
	if err != nil {
		return nil, false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer api.pool().Send(api.drain)
	app := api.appClass.Send(api.applicationWithPID, pid)
	if app == 0 || api.messagePID(app, api.processIdentifier) != pid || !api.guiApplication(app) ||
		!api.matchesExecutable(app, executable) {
		return nil, false
	}
	if len(cachedPNG) != 0 {
		return nil, true
	}
	return api.renderIcon(app), true
}

func (api *darwinAppIconAPI) matchesExecutable(app objc.ID, executable string) bool {
	if !api.messageBool(app.Send(api.bundleURL), api.isFileURL) {
		return false
	}
	url := app.Send(api.executableURL)
	if !api.messageBool(url, api.isFileURL) {
		return false
	}
	path := make([]byte, len(executable)+1)
	return api.messagePath(url, api.urlPath, &path[0], uintptr(len(path))) &&
		path[len(executable)] == 0 && string(path[:len(executable)]) == executable
}

func (api *darwinAppIconAPI) renderIcon(app objc.ID) []byte {
	// NSRunningApplication is thread-safe. Serialize access to its NSImage,
	// which may be shared between concurrent callers by AppKit.
	api.drawMu.Lock()
	defer api.drawMu.Unlock()
	icon := app.Send(api.icon)
	if icon == 0 {
		return nil
	}
	const size = processicon.MaxDimension
	sRGB := api.colorSpaceClass.Send(api.sRGBColorSpace).Send(api.cgColorSpace)
	bitmap := api.createBitmap(nil, size, size, darwinIconBitsPerComponent, darwinIconStride, sRGB, darwinAlphaLastRGBA)
	if bitmap == 0 {
		return nil
	}
	defer api.release(bitmap)
	data := api.bitmapData(bitmap)
	if data == nil {
		return nil
	}
	pixels := unsafe.Slice(data, size*darwinIconStride)
	clear(pixels)
	if !api.drawIcon(icon, bitmap) {
		return nil
	}
	for i := 3; i < len(pixels); i += 4 {
		if pixels[i] != 0 {
			return encodeDarwinIcon(pixels)
		}
	}
	return nil
}

func (api *darwinAppIconAPI) drawIcon(icon objc.ID, bitmap uintptr) bool {
	context := api.graphicsClass.Send(api.graphicsContext, bitmap, false)
	if context == 0 {
		return false
	}
	api.graphicsClass.Send(api.saveState)
	defer api.graphicsClass.Send(api.restoreState)
	api.graphicsClass.Send(api.setContext, context)
	context.Send(api.interpolation, uintptr(darwinInterpolationHigh))
	api.messageDraw(icon, api.drawInRect, darwinIconRect{
		Width: processicon.MaxDimension, Height: processicon.MaxDimension,
	})
	return true
}

func encodeDarwinIcon(pixels []byte) []byte {
	const size = processicon.MaxDimension
	icon := image.RGBA{Pix: pixels, Stride: darwinIconStride, Rect: image.Rect(0, 0, size, size)}
	var out bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&out, &icon); err != nil {
		return nil
	}
	return out.Bytes()
}
