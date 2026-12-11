package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/png"
	"math"
	"os"
	"os/signal"
	"syscall"

	"github.com/gen2brain/folio/pdf"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

type viewer struct {
	wr       *bufio.Writer
	path     string
	page     int
	numPages int

	cols, rows   int
	cellW, cellH float64

	id         int
	nextID     int
	imgW, imgH int

	zoom                   float64
	scale, visH, visW      float64
	placeRows, placeCols   int
	srcY, srcX, maxY, maxX int
	step                   int

	my, mx int
}

const margin = 10

func rasterPDF(path string, page int) (*image.RGBA, error) {
	doc, err := pdf.Open(path)
	if err != nil {
		return nil, err
	}
	defer doc.Close()
	p, err := doc.Page(page)
	if err != nil {
		return nil, err
	}
	img, err := p.ImageDPI(150)
	if err != nil {
		return nil, err
	}
	return img, nil
}

func (v *viewer) measureTerm() {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		panic(err)
	}
	v.cellW = float64(ws.Xpixel) / float64(ws.Col)
	v.cellH = float64(ws.Ypixel) / float64(ws.Row)

	v.mx = int(math.Round(margin / v.cellW))
	v.my = int(math.Round(margin / v.cellH))

	v.cols = int(ws.Col) - 2*v.mx
	v.rows = int(ws.Row) - 2*v.my
}

func (v *viewer) setZoom(z float64) {
	cx := float64(v.srcX) + v.visW/2
	cy := float64(v.srcY) + v.visH/2
	v.zoom = min(max(z, 0.2), 5)
	v.layout()
	v.srcX = max(0, min(int(cx-v.visW/2), v.maxX))
	v.srcY = max(0, min(int(cy-v.visH/2), v.maxY))
}

func (v *viewer) layout() {
	v.scale = v.zoom * float64(v.cols) * v.cellW / float64(v.imgW)

	v.visH = float64(v.rows) * v.cellH / v.scale
	v.placeRows = v.rows
	if v.visH > float64(v.imgH) {
		v.visH = float64(v.imgH)
		v.placeRows = int(math.Round(float64(v.imgH) * v.scale / v.cellH))
	}
	v.maxY = max(0, v.imgH-int(v.visH))
	v.srcY = min(v.srcY, v.maxY)

	v.visW = float64(v.cols) * v.cellW / v.scale
	v.placeCols = v.cols
	if v.visW > float64(v.imgW) {
		v.visW = float64(v.imgW)
		v.placeCols = int(math.Round(float64(v.imgW) * v.scale / v.cellW))
	}
	v.maxX = max(0, v.imgW-int(v.visW))
	v.srcX = min(v.srcX, v.maxX)

	v.step = int(v.cellH/v.scale) * 3
}

func (v *viewer) loadPage(atBottom bool) {
	img, err := rasterPDF(v.path, v.page)
	if err != nil {
		panic(err)
	}
	b := img.Bounds()
	v.imgW, v.imgH = b.Dx(), b.Dy()

	old := v.id
	v.nextID++
	v.id = v.nextID
	v.upload(v.id, img)

	v.srcY = 0
	v.layout()
	if atBottom {
		v.srcY = v.maxY
	}
	v.draw()
	if old != 0 && old != v.id {
		fmt.Fprintf(v.wr, "\033_Ga=d,d=I,i=%d,q=2\033\\", old)
		v.wr.Flush()
	}
}

func (v *viewer) upload(id int, img *image.RGBA) {
	base64Str := base64.StdEncoding.EncodeToString(img.Pix)
	fmt.Fprint(v.wr, "\x1b[?1049h\x1b[2J\x1b[H")

	for offset := 0; offset < len(base64Str); offset += 4096 {
		more := 1
		imgEnd := min(offset+4096, len(base64Str))
		if imgEnd == len(base64Str) {
			more = 0
		}
		if offset == 0 {
			fmt.Fprintf(v.wr, "\033_Gf=32,s=%d,v=%d,a=t,i=%d,q=0,m=%d;%s\033\\",
				v.imgW, v.imgH, id, more, base64Str[offset:imgEnd])
		} else {
			fmt.Fprintf(v.wr, "\033_Gm=%d;%s\033\\", more, base64Str[offset:imgEnd])
		}
	}
}

func (v *viewer) draw() {
	row := v.my + 1 + (v.rows-v.placeRows)/2
	col := v.mx + 1 + (v.cols-v.placeCols)/2
	fmt.Fprintf(v.wr, "\x1b[%d;%dH", row, col)
	fmt.Fprintf(v.wr, "\033_Ga=p,i=%d,p=1,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,C=1,q=2\033\\",
		v.id, v.srcX, v.srcY, int(v.visW), int(v.visH), v.placeCols, v.placeRows)
	v.wr.Flush()
}

func (v *viewer) countPages() (int, error) {
	doc, err := pdf.Open(v.path)
	if err != nil {
		return 0, err
	}
	defer doc.Close()
	return doc.NumPages(), nil
}

func main() {
	if len(os.Args) == 1 {
		panic("Must provide pdf path")
	}
	var err error
	v := &viewer{
		id:   1,
		path: os.Args[1],
		wr:   bufio.NewWriterSize(os.Stdout, 1<<20),
		zoom: 1.0,
	}
	v.numPages, err = v.countPages()
	if err != nil {
		panic(err)
	}

	oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		panic(err)
	}
	defer term.Restore(int(os.Stdin.Fd()), oldState)

	v.measureTerm()
	v.loadPage(false)

	fmt.Fprint(os.Stdout, "\x1b[?1049h")
	defer fmt.Fprint(os.Stdout, "\x1b[?1049l")

	keys := make(chan byte)
	go func() {
		r := bufio.NewReader(os.Stdin)
		for {
			b, err := r.ReadByte()
			if err != nil {
				close(keys)
				break
			}
			keys <- b
		}
	}()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)

	var buf bytes.Buffer
	logFile, err := os.OpenFile("stdin.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		panic(err)
	}
	defer logFile.Close()

	for {
		select {
		case <-winch:
			v.measureTerm()
			v.layout()
			v.draw()
		case b, ok := <-keys:
			if !ok {
				return
			}
			fmt.Fprintf(&buf, "%q\n", b)
			buf.WriteTo(logFile)

			switch b {
			case 'q', 3:
				return
			case 'j':
				v.srcY = min(v.srcY+v.step, v.maxY)
			case 'k':
				v.srcY = max(v.srcY-v.step, 0)
			case 'l':
				if v.page < v.numPages-1 {
					v.page++
					v.loadPage(false)
				}
				continue
			case 'h':
				if v.page > 0 {
					v.page--
					v.loadPage(true)
				}
				continue
			case '+', '=':
				v.setZoom(v.zoom * 1.1)
			case '-':
				v.setZoom(v.zoom / 1.1)
			case '0':
				v.setZoom(1.0)
			case 'H':
				v.srcX = max(v.srcX-v.step, 0)
			case 'L':
				v.srcX = min(v.srcX+v.step, v.maxX)
			default:
				continue
			}
			v.draw()
		}
	}
}
