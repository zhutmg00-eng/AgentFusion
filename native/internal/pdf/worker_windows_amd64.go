package pdf

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"math"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	combase      = windows.NewLazySystemDLL("combase.dll")
	memoryStream = windows.NewLazySystemDLL("ole32.dll").NewProc("CreateStreamOnHGlobal")
	wrapStream   = windows.NewLazySystemDLL("shcore.dll").NewProc("CreateRandomAccessStreamOverStream")
)

// Windows SDK windows.data.pdf.h, asyncinfo.h. This ABI is used only by
// the disposable x64 worker. Unrecoverable HRESULTs abort this document.
type object struct{ vtable *[32]uintptr }

func check(hr uintptr) {
	if int32(hr) < 0 {
		panic(fmt.Sprintf("HRESULT 0x%08x", uint32(hr)))
	}
}

//go:uintptrescapes
func (o *object) call(slot int, args ...uintptr) {
	hr, _, _ := syscall.SyscallN(o.vtable[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	check(hr)
	runtime.KeepAlive(o)
}
func (o *object) release() { syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o))) }
func (o *object) query(id string) *object {
	iid, err := windows.GUIDFromString(id)
	if err != nil {
		panic(err)
	}
	var p *object
	o.call(0, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&p)))
	return p
}
func (o *object) await(result **object) {
	defer o.release()
	info := o.query("{00000036-0000-0000-C000-000000000046}") // IAsyncInfo
	defer info.release()
	for {
		var status uint32
		info.call(7, uintptr(unsafe.Pointer(&status)))
		if status != 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if result == nil {
		o.call(8)
	} else {
		o.call(8, uintptr(unsafe.Pointer(result)))
	}
}
func activate(class string, factory bool) *object {
	str, _ := windows.UTF16FromString(class)
	var h uintptr
	hr, _, _ := combase.NewProc("WindowsCreateString").Call(uintptr(unsafe.Pointer(&str[0])), uintptr(len(str)-1), uintptr(unsafe.Pointer(&h)))
	check(hr)
	defer combase.NewProc("WindowsDeleteString").Call(h)
	var obj *object
	if factory {
		iid, _ := windows.GUIDFromString("{433A0B5F-C007-4788-90F2-08143D922599}")
		hr, _, _ = combase.NewProc("RoGetActivationFactory").Call(h, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&obj)))
	} else {
		hr, _, _ = combase.NewProc("RoActivateInstance").Call(h, uintptr(unsafe.Pointer(&obj)))
	}
	check(hr)
	return obj
}

func stream(b []byte) (*object, *object) {
	var mem *object
	hr, _, _ := memoryStream.Call(0, 1, uintptr(unsafe.Pointer(&mem)))
	check(hr)
	if len(b) > 0 {
		mem.call(4, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0)
		mem.call(5, 0, 0, 0)
	}
	iid, _ := windows.GUIDFromString("{905A0FE1-BC53-11DF-8C49-001E4FC686DA}")
	var ras *object
	hr, _, _ = wrapStream.Call(uintptr(unsafe.Pointer(mem)), 0, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&ras)))
	check(hr)
	return mem, ras
}

func raster(doc *object, index, width uint32) *image.RGBA {
	var page *object
	doc.call(6, uintptr(index), uintptr(unsafe.Pointer(&page)))
	defer page.release()
	closable := page.query("{30D5A829-7FA4-4026-83BB-D75BAE4EA99E}")
	defer closable.release()
	defer closable.call(6)
	var size [2]float32
	page.call(10, uintptr(unsafe.Pointer(&size)))
	ratio := float64(size[1]) / float64(size[0])
	if !(ratio >= 0.01 && ratio <= 100) {
		panic("page size")
	}
	dpi, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("GetDpiForSystem").Call()
	scale := math.Max(1, float64(dpi)/96)
	w := min(float64(width), (maxSide-4)/ratio, math.Sqrt((maxPixels-32768)/ratio)) / scale
	h := max(1, int(math.Round(w*ratio)))
	opt := activate("Windows.Data.Pdf.PdfPageRenderOptions", false)
	defer opt.release()
	opt.call(9, uintptr(max(1, int(w))))
	opt.call(11, uintptr(h))
	dest, out := stream(nil)
	defer dest.release()
	defer out.release()
	var op *object
	page.call(7, uintptr(unsafe.Pointer(out)), uintptr(unsafe.Pointer(opt)), uintptr(unsafe.Pointer(&op)))
	op.await(nil)
	var length uint64
	dest.call(5, 0, 2, uintptr(unsafe.Pointer(&length))) // IStream::Seek
	if length == 0 || length > 40<<20 {
		panic("frame size")
	}
	dest.call(5, 0, 0, 0)
	buf := make([]byte, length)
	var n uint32
	dest.call(3, uintptr(unsafe.Pointer(&buf[0])), uintptr(length), uintptr(unsafe.Pointer(&n)))
	if uint64(n) != length {
		panic("short frame")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(buf))
	if err != nil || cfg.Width > maxSide || cfg.Height > maxSide || cfg.Width*cfg.Height > maxPixels {
		panic("bad frame")
	}
	img, err := png.Decode(bytes.NewReader(buf))
	if err != nil {
		panic(err)
	}
	rgba := image.NewRGBA(img.Bounds())
	draw.Draw(rgba, rgba.Bounds(), img, image.Point{}, draw.Src)
	return rgba
}

func Worker() (code int) {
	// Do not accept files via a direct invocation of the worker flag.
	const tokenIsAppContainer = 29
	var sandboxed, n uint32
	if windows.GetTokenInformation(windows.GetCurrentProcessToken(), tokenIsAppContainer, (*byte)(unsafe.Pointer(&sandboxed)), 4, &n) != nil || sandboxed != 1 {
		return 1
	}
	runtime.LockOSThread()
	windows.NewLazySystemDLL("user32.dll").NewProc("SetProcessDPIAware").Call()
	defer runtime.UnlockOSThread()
	defer func() {
		if recover() != nil {
			binary.Write(os.Stdout, binary.LittleEndian, [2]uint32{})
			code = 1
		}
	}()
	hr, _, _ := combase.NewProc("RoInitialize").Call(1)
	check(hr)
	defer combase.NewProc("RoUninitialize").Call()
	var length uint32
	if binary.Read(os.Stdin, binary.LittleEndian, &length) != nil || length == 0 || length > MaxBytes {
		return 1
	}
	b := make([]byte, length)
	if _, err := io.ReadFull(os.Stdin, b); err != nil {
		return 1
	}
	mem, input := stream(b)
	defer mem.release()
	defer input.release()
	factory := activate("Windows.Data.Pdf.PdfDocument", true)
	defer factory.release()
	var op, doc *object
	factory.call(8, uintptr(unsafe.Pointer(input)), uintptr(unsafe.Pointer(&op)))
	op.await(&doc)
	defer doc.release()
	var pages uint32
	doc.call(7, uintptr(unsafe.Pointer(&pages)))
	if pages == 0 || pages > maxPages {
		panic("page count")
	}
	if binary.Write(os.Stdout, binary.LittleEndian, pages) != nil {
		return 1
	}
	for {
		var req [2]uint32
		if binary.Read(os.Stdin, binary.LittleEndian, &req) != nil {
			return 0
		}
		if req[0] >= pages || req[1] == 0 || req[1] > maxSide {
			return 1
		}
		img := raster(doc, req[0], req[1])
		size := [2]uint32{uint32(img.Rect.Dx()), uint32(img.Rect.Dy())}
		if binary.Write(os.Stdout, binary.LittleEndian, size) != nil {
			return 1
		}
		if _, err := os.Stdout.Write(img.Pix); err != nil {
			return 1
		}
	}
}
