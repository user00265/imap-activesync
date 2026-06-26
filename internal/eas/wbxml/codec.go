package wbxml

import (
	"bytes"
	"errors"
	"fmt"
	"math"
)

// WBXML header and global tokens used by EAS ([MS-ASWBXML] section 3 example).
const (
	versionByte = 0x03 // WBXML version 1.3
	publicID    = 0x01 // unknown public identifier
	charsetUTF8 = 0x6A // IANA MIBenum 106 (UTF-8)
	strTableLen = 0x00 // no string table

	gtSwitchPage = 0x00
	gtEnd        = 0x01
	gtLiteral    = 0x04 // LITERAL tag (string-table tag name) — EAS forbids it
	gtStrI       = 0x03
	gtStrT       = 0x83 // STR_T (string-table reference) — EAS forbids string tables
	gtOpaque     = 0xC3

	contentBit = 0x40
	attrBit    = 0x80
	tokenMask  = 0x3F
)

// ErrMalformed indicates the input is not a well-formed EAS WBXML document.
var ErrMalformed = errors.New("wbxml: malformed document")

// Marshal encodes an element tree into an EAS WBXML document.
func Marshal(root *Element) ([]byte, error) {
	if root == nil {
		return nil, fmt.Errorf("%w: nil root", ErrMalformed)
	}
	var buf bytes.Buffer
	buf.WriteByte(versionByte)
	writeMBUint(&buf, publicID)
	writeMBUint(&buf, charsetUTF8)
	writeMBUint(&buf, strTableLen)

	page := byte(0) // WBXML starts on code page 0.
	if err := writeElement(&buf, root, &page); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeElement(buf *bytes.Buffer, e *Element, page *byte) error {
	if e == nil {
		return fmt.Errorf("%w: nil element", ErrMalformed)
	}
	if e.Tag.Name() == "" {
		return fmt.Errorf("wbxml: unknown tag 0x%04X", uint16(e.Tag))
	}
	if e.hasStr && bytes.IndexByte([]byte(e.str), 0x00) >= 0 {
		return fmt.Errorf("wbxml: %s: inline string contains NUL", e.Tag.Name())
	}

	if p := e.Tag.Page(); p != *page {
		buf.WriteByte(gtSwitchPage)
		buf.WriteByte(p)
		*page = p
	}

	token := e.Tag.Token()
	content := e.hasContent()
	if content {
		token |= contentBit
	}
	buf.WriteByte(token)
	if !content {
		return nil
	}

	if e.hasStr {
		buf.WriteByte(gtStrI)
		buf.WriteString(e.str)
		buf.WriteByte(0x00)
	}
	if n := len(e.data); n > 0 {
		if n > math.MaxUint32 {
			return fmt.Errorf("wbxml: %s: opaque data too large (%d bytes)", e.Tag.Name(), n)
		}
		buf.WriteByte(gtOpaque)
		writeMBUint(buf, uint32(n)) // #nosec G115 -- bounded by the check above
		buf.Write(e.data)
	}
	for _, c := range e.Children {
		if err := writeElement(buf, c, page); err != nil {
			return err
		}
	}
	buf.WriteByte(gtEnd)
	return nil
}

// writeMBUint writes v as a WBXML multi-byte integer (mb_u_int32): 7 bits per
// byte, big-endian, with the high bit set on every byte except the last.
func writeMBUint(buf *bytes.Buffer, v uint32) {
	var tmp [5]byte
	i := len(tmp) - 1
	tmp[i] = byte(v & 0x7F)
	for v >>= 7; v > 0; v >>= 7 {
		i--
		tmp[i] = byte(v&0x7F) | 0x80
	}
	buf.Write(tmp[i:])
}

// Unmarshal decodes an EAS WBXML document into an element tree.
func Unmarshal(data []byte) (*Element, error) {
	d := &decoder{buf: data}
	if err := d.header(); err != nil {
		return nil, err
	}
	page := byte(0)
	root, err := d.element(&page)
	if err != nil {
		return nil, err
	}
	// A WBXML document body is exactly one root element; trailing bytes mean a
	// truncated/padded or concatenated payload — reject rather than silently
	// ignore them.
	if d.pos != len(d.buf) {
		return nil, fmt.Errorf("%w: %d trailing bytes after the root element", ErrMalformed, len(d.buf)-d.pos)
	}
	return root, nil
}

type decoder struct {
	buf []byte
	pos int
}

func (d *decoder) header() error {
	ver, err := d.readByte()
	if err != nil {
		return err
	}
	if ver != versionByte {
		return fmt.Errorf("%w: unsupported WBXML version 0x%02X", ErrMalformed, ver)
	}
	// Public identifier, charset, and string-table length. EAS fixes these, but
	// read them structurally rather than assuming exact bytes.
	if _, err = d.readMBUint(); err != nil {
		return err
	}
	if _, err = d.readMBUint(); err != nil {
		return err
	}
	strTbl, err := d.readMBUint()
	if err != nil {
		return err
	}
	if strTbl > 0 {
		if _, err = d.readN(int(strTbl)); err != nil {
			return err
		}
	}
	return nil
}

// element reads optional page switches followed by one start tag and its
// content — the document's single root element.
func (d *decoder) element(page *byte) (*Element, error) {
	for {
		b, err := d.readByte()
		if err != nil {
			return nil, err
		}
		switch b {
		case gtSwitchPage:
			p, err := d.readByte()
			if err != nil {
				return nil, err
			}
			*page = p
		case gtEnd:
			return nil, fmt.Errorf("%w: unexpected END", ErrMalformed)
		default:
			return d.startTag(b, page, 1)
		}
	}
}

// maxDepth bounds element nesting on decode. EAS documents nest only a handful of
// levels; a low cap turns an adversarial deeply-nested payload from an untrusted
// device into a clean error instead of an unrecoverable stack overflow.
const maxDepth = 100

func (d *decoder) startTag(b byte, page *byte, depth int) (*Element, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%w: element nesting exceeds %d levels", ErrMalformed, maxDepth)
	}
	// EAS WBXML uses no attributes. Reject the attribute bit (0x80) explicitly
	// rather than masking it away (which would silently alias an attr-start token
	// onto an unrelated tag).
	if b&attrBit != 0 {
		return nil, fmt.Errorf("%w: attribute tokens are not supported (byte 0x%02X)", ErrMalformed, b)
	}
	tag := Tag(uint16(*page)<<8 | uint16(b&tokenMask))
	if tag.Name() == "" {
		return nil, fmt.Errorf("%w: unknown tag page %d token 0x%02X", ErrMalformed, *page, b&tokenMask)
	}
	e := &Element{Tag: tag}
	if b&contentBit != 0 {
		if err := d.content(e, page, depth); err != nil {
			return nil, err
		}
	}
	return e, nil
}

func (d *decoder) content(e *Element, page *byte, depth int) error {
	for {
		b, err := d.readByte()
		if err != nil {
			return err
		}
		switch b {
		case gtEnd:
			return nil
		case gtSwitchPage:
			p, err := d.readByte()
			if err != nil {
				return err
			}
			*page = p
		case gtStrT, gtLiteral:
			// EAS forbids string tables ([MS-ASWBXML] §2.1.3); reject STR_T and
			// LITERAL explicitly instead of misdecoding them as a tag/unknown token.
			return fmt.Errorf("%w: string-table token 0x%02X is not allowed", ErrMalformed, b)
		case gtStrI:
			s, err := d.readCString()
			if err != nil {
				return err
			}
			e.str += s
			e.hasStr = true
		case gtOpaque:
			n, err := d.readMBUint()
			if err != nil {
				return err
			}
			b, err := d.readN(int(n))
			if err != nil {
				return err
			}
			e.data = append(e.data, b...)
		default:
			child, err := d.startTag(b, page, depth+1)
			if err != nil {
				return err
			}
			e.Children = append(e.Children, child)
		}
	}
}

func (d *decoder) readByte() (byte, error) {
	if d.pos >= len(d.buf) {
		return 0, fmt.Errorf("%w: unexpected end of input", ErrMalformed)
	}
	b := d.buf[d.pos]
	d.pos++
	return b, nil
}

func (d *decoder) readN(n int) ([]byte, error) {
	if n < 0 || d.pos+n > len(d.buf) {
		return nil, fmt.Errorf("%w: truncated data (want %d bytes)", ErrMalformed, n)
	}
	b := d.buf[d.pos : d.pos+n]
	d.pos += n
	return b, nil
}

func (d *decoder) readCString() (string, error) {
	i := bytes.IndexByte(d.buf[d.pos:], 0x00)
	if i < 0 {
		return "", fmt.Errorf("%w: unterminated inline string", ErrMalformed)
	}
	s := string(d.buf[d.pos : d.pos+i])
	d.pos += i + 1 // consume the NUL
	return s, nil
}

func (d *decoder) readMBUint() (uint32, error) {
	var v uint32
	for range 5 { // mb_u_int32 is at most 5 bytes
		b, err := d.readByte()
		if err != nil {
			return 0, err
		}
		if v > 0x01FFFFFF { // v<<7 would shift bits past 32; mb_u_int32 is 32-bit
			return 0, fmt.Errorf("%w: multi-byte integer overflows 32 bits", ErrMalformed)
		}
		v = v<<7 | uint32(b&0x7F)
		if b&0x80 == 0 {
			return v, nil
		}
	}
	return 0, fmt.Errorf("%w: multi-byte integer too long", ErrMalformed)
}
