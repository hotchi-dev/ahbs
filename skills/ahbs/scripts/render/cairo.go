package main

/*
#cgo linux LDFLAGS: -l:libcairo.so.2
#cgo darwin LDFLAGS: -L/opt/homebrew/lib -lcairo
#include <stdlib.h>
typedef void cairo_t;
typedef void cairo_surface_t;
typedef struct {double xb,yb,w,h,adv,ya;} ext;
extern cairo_surface_t *cairo_pdf_surface_create(const char*,double,double);
extern void cairo_pdf_surface_restrict_to_version(cairo_surface_t*,int);
extern void cairo_pdf_surface_set_metadata(cairo_surface_t*,int,const char*);
extern int cairo_pdf_surface_add_outline(cairo_surface_t*,int,const char*,const char*,int);
extern cairo_t *cairo_create(cairo_surface_t*);
extern void cairo_destroy(cairo_t*);
extern int cairo_status(cairo_t*);
extern void cairo_surface_finish(cairo_surface_t*);
extern void cairo_surface_destroy(cairo_surface_t*);
extern int cairo_surface_status(cairo_surface_t*);
extern void cairo_show_page(cairo_t*);
extern void cairo_set_source_rgb(cairo_t*,double,double,double);
extern void cairo_set_source_rgba(cairo_t*,double,double,double,double);
extern void cairo_move_to(cairo_t*,double,double);
extern void cairo_line_to(cairo_t*,double,double);
extern void cairo_set_line_width(cairo_t*,double);
extern void cairo_set_dash(cairo_t*,const double*,int,double);
extern void cairo_stroke(cairo_t*);
extern void cairo_close_path(cairo_t*);
extern void cairo_rectangle(cairo_t*,double,double,double,double);
extern void cairo_fill(cairo_t*);
extern void cairo_new_sub_path(cairo_t*);
extern void cairo_arc(cairo_t*,double,double,double,double,double);
extern void cairo_select_font_face(cairo_t*,const char*,int,int);
extern void cairo_set_font_size(cairo_t*,double);
extern void cairo_text_extents(cairo_t*,const char*,ext*);
extern void cairo_show_text(cairo_t*,const char*);
extern void cairo_tag_begin(cairo_t*,const char*,const char*);
extern void cairo_tag_end(cairo_t*,const char*);
*/
import "C"
import (
	"fmt"
	"math"
	"strings"
	"unsafe"
)

const (
	PW = 540.0
	PH = 720.0
	ML = 36.0
	UW = PW - ML*2

	cBG   = 0x0f1216
	cInk  = 0xeef1f4
	cSoft = 0xb3bcc6
	cDim  = 0x8a949f
	cRule = 0x2a3038
	cAxis = 0x4a535d
	cBand = 0x353d47
	cMiss = 0xdc3c3d

	wReg  = 0
	wBold = 1
)

type PDF struct {
	doc, cr unsafe.Pointer
	page    int
	total   int
	titles  []string
	face    string
}

func cstr(s string) *C.char { return C.CString(s) }
func cfree(p *C.char)       { C.free(unsafe.Pointer(p)) }

func newPDF(path, title, author string, totalPages int) *PDF {
	p := cstr(path)
	defer cfree(p)
	doc := C.cairo_pdf_surface_create(p, C.double(PW), C.double(PH))
	C.cairo_pdf_surface_restrict_to_version(doc, 0)
	cr := C.cairo_create(doc)

	mt := cstr(title)
	defer cfree(mt)
	C.cairo_pdf_surface_set_metadata(doc, 0, mt)
	ma := cstr(author)
	defer cfree(ma)
	C.cairo_pdf_surface_set_metadata(doc, 1, ma)

	return &PDF{doc: doc, cr: cr, total: totalPages, face: "Lato"}
}

func (p *PDF) finish() error {
	for i, t := range p.titles {
		nt := cstr(fmt.Sprintf("%02d · %s", i+1, t))
		dst := cstr(fmt.Sprintf("page=%d pos=[0.0 0.0]", i+1))
		C.cairo_pdf_surface_add_outline(p.doc, 0, nt, dst, 0)
		cfree(nt)
		cfree(dst)
	}
	st := C.cairo_status(p.cr)
	C.cairo_destroy(p.cr)
	C.cairo_surface_finish(p.doc)
	sst := C.cairo_surface_status(p.doc)
	C.cairo_surface_destroy(p.doc)
	if st != 0 || sst != 0 {
		return fmt.Errorf("cairo error: ctx=%d surface=%d", int(st), int(sst))
	}
	return nil
}

func (p *PDF) rgb(hex int, alpha float64) {
	r := float64((hex>>16)&0xff) / 255.0
	g := float64((hex>>8)&0xff) / 255.0
	b := float64(hex&0xff) / 255.0
	if alpha >= 0.999 {
		C.cairo_set_source_rgb(p.cr, C.double(r), C.double(g), C.double(b))
	} else {
		C.cairo_set_source_rgba(p.cr, C.double(r), C.double(g), C.double(b), C.double(alpha))
	}
}

func (p *PDF) font(size float64, weight int) {
	f := cstr(p.face)
	defer cfree(f)
	C.cairo_select_font_face(p.cr, f, 0, C.int(weight))
	C.cairo_set_font_size(p.cr, C.double(size))
}

func (p *PDF) textWidth(s string, size float64, weight int) float64 {
	p.font(size, weight)
	cs := cstr(s)
	defer cfree(cs)
	var e C.ext
	C.cairo_text_extents(p.cr, cs, &e)
	return float64(e.adv)
}

func (p *PDF) drawText(x, y float64, s string, size float64, weight, col int) {
	p.font(size, weight)
	p.rgb(col, 1)
	cs := cstr(s)
	defer cfree(cs)
	C.cairo_move_to(p.cr, C.double(x), C.double(y))
	C.cairo_show_text(p.cr, cs)
}

func (p *PDF) drawTextRight(rightX, y float64, s string, size float64, weight, col int) {
	w := p.textWidth(s, size, weight)
	p.drawText(rightX-w, y, s, size, weight, col)
}

func (p *PDF) drawTextCenter(cx, y float64, s string, size float64, weight, col int) {
	w := p.textWidth(s, size, weight)
	p.drawText(cx-w/2, y, s, size, weight, col)
}

func (p *PDF) wrapLines(s string, maxW, size float64, weight int) []string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return nil
	}
	var lines []string
	cur := words[0]
	for _, w := range words[1:] {
		cand := cur + " " + w
		if p.textWidth(cand, size, weight) <= maxW {
			cur = cand
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	lines = append(lines, cur)
	return lines
}

func (p *PDF) drawWrapped(x, y, maxW float64, s string, size, lineH float64, weight, col int) float64 {
	lines := p.wrapLines(s, maxW, size, weight)
	for _, ln := range lines {
		p.drawText(x, y, ln, size, weight, col)
		y += lineH
	}
	return y
}

func (p *PDF) fillRect(x, y, w, h float64, col int, alpha float64) {
	p.rgb(col, alpha)
	C.cairo_rectangle(p.cr, C.double(x), C.double(y), C.double(w), C.double(h))
	C.cairo_fill(p.cr)
}

func (p *PDF) strokeRect(x, y, w, h, lw float64, col int, alpha float64) {
	p.rgb(col, alpha)
	C.cairo_set_line_width(p.cr, C.double(lw))
	C.cairo_rectangle(p.cr, C.double(x), C.double(y), C.double(w), C.double(h))
	C.cairo_stroke(p.cr)
}

func (p *PDF) roundPath(x, y, w, h, r float64) {
	if r > h/2 {
		r = h / 2
	}
	if r > w/2 {
		r = w / 2
	}
	C.cairo_new_sub_path(p.cr)
	C.cairo_arc(p.cr, C.double(x+w-r), C.double(y+r), C.double(r), C.double(-math.Pi/2), 0)
	C.cairo_arc(p.cr, C.double(x+w-r), C.double(y+h-r), C.double(r), 0, C.double(math.Pi/2))
	C.cairo_arc(p.cr, C.double(x+r), C.double(y+h-r), C.double(r), C.double(math.Pi/2), C.double(math.Pi))
	C.cairo_arc(p.cr, C.double(x+r), C.double(y+r), C.double(r), C.double(math.Pi), C.double(3*math.Pi/2))
	C.cairo_close_path(p.cr)
}

func (p *PDF) card(x, y, w, h, r float64, fillCol, borderCol int) {
	p.roundPath(x, y, w, h, r)
	p.rgb(fillCol, 1)
	C.cairo_fill(p.cr)
	if borderCol != 0 {
		p.roundPath(x, y, w, h, r)
		p.rgb(borderCol, 1)
		C.cairo_set_line_width(p.cr, 0.8)
		C.cairo_stroke(p.cr)
	}
}

func (p *PDF) pill(x, y, w, h float64, fillCol int, alpha float64) {
	p.roundPath(x, y, w, h, h/2)
	p.rgb(fillCol, alpha)
	C.cairo_fill(p.cr)
}

func (p *PDF) line(x1, y1, x2, y2, lw float64, col int, alpha float64) {
	p.rgb(col, alpha)
	C.cairo_set_line_width(p.cr, C.double(lw))
	C.cairo_move_to(p.cr, C.double(x1), C.double(y1))
	C.cairo_line_to(p.cr, C.double(x2), C.double(y2))
	C.cairo_stroke(p.cr)
}

func (p *PDF) dashedLine(x1, y1, x2, y2, lw float64, col int, alpha float64) {
	d := [2]C.double{3.0, 2.5}
	C.cairo_set_dash(p.cr, &d[0], 2, 0)
	p.line(x1, y1, x2, y2, lw, col, alpha)
	C.cairo_set_dash(p.cr, nil, 0, 0)
}

func (p *PDF) circle(cx, cy, r float64, fillCol int, alpha float64) {
	C.cairo_new_sub_path(p.cr)
	C.cairo_arc(p.cr, C.double(cx), C.double(cy), C.double(r), 0, C.double(2*math.Pi))
	p.rgb(fillCol, alpha)
	C.cairo_fill(p.cr)
}

func (p *PDF) linkRect(x, y, w, h float64, destPage int) {
	tag := cstr("Link")
	attr := cstr(fmt.Sprintf("rect=[%.2f %.2f %.2f %.2f] page=%d pos=[0.0 0.0]", x, y, w, h, destPage))
	C.cairo_tag_begin(p.cr, tag, attr)
	C.cairo_tag_end(p.cr, tag)
	cfree(tag)
	cfree(attr)
}

// poly fills a closed polygon.
func (p *PDF) poly(pts [][2]float64, col int, alpha float64) {
	for i, q := range pts {
		if i == 0 {
			C.cairo_move_to(p.cr, C.double(q[0]), C.double(q[1]))
		} else {
			C.cairo_line_to(p.cr, C.double(q[0]), C.double(q[1]))
		}
	}
	C.cairo_close_path(p.cr)
	p.rgb(col, alpha)
	C.cairo_fill(p.cr)
}

// path strokes an open polyline.
func (p *PDF) path(pts [][2]float64, lw float64, col int) {
	for i, q := range pts {
		if i == 0 {
			C.cairo_move_to(p.cr, C.double(q[0]), C.double(q[1]))
		} else {
			C.cairo_line_to(p.cr, C.double(q[0]), C.double(q[1]))
		}
	}
	p.rgb(col, 1)
	C.cairo_set_line_width(p.cr, C.double(lw))
	C.cairo_stroke(p.cr)
}

func (p *PDF) nextPage(title string) {
	if p.page > 0 {
		C.cairo_show_page(p.cr)
	}
	p.page++
	p.titles = append(p.titles, title)
	p.fillRect(0, 0, PW, PH, cBG, 1)
}

func (p *PDF) fillPath() { C.cairo_fill(p.cr) }
