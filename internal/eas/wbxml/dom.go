package wbxml

// Element is a node in an EAS WBXML document tree. A node carries exactly one
// kind of content: child elements, an inline string, opaque bytes, or nothing
// (an empty element). EAS does not mix content kinds within one element.
type Element struct {
	Tag      Tag
	Children []*Element

	str    string
	hasStr bool
	data   []byte
}

// Node returns a container element holding the given children. With no
// children it encodes as an empty element.
func Node(tag Tag, children ...*Element) *Element {
	return &Element{Tag: tag, Children: children}
}

// Text returns a leaf element carrying an inline string value.
func Text(tag Tag, s string) *Element {
	return &Element{Tag: tag, str: s, hasStr: true}
}

// Opaque returns a leaf element carrying opaque binary data (for example a MIME
// body), encoded with the WBXML OPAQUE token.
func Opaque(tag Tag, b []byte) *Element {
	return &Element{Tag: tag, data: b}
}

// Empty returns an element with no content (for example a boolean flag tag).
func Empty(tag Tag) *Element {
	return &Element{Tag: tag}
}

// Append adds children and returns the element for chaining.
func (e *Element) Append(children ...*Element) *Element {
	e.Children = append(e.Children, children...)
	return e
}

// hasContent reports whether the element encodes with the WBXML content bit.
func (e *Element) hasContent() bool {
	return len(e.Children) > 0 || e.hasStr || len(e.data) > 0
}

// Str returns the element's inline string content (empty if none).
func (e *Element) Str() string { return e.str }

// HasText reports whether the element carries inline string content.
func (e *Element) HasText() bool { return e.hasStr }

// Bytes returns the element's opaque content (nil if none).
func (e *Element) Bytes() []byte { return e.data }

// Child returns the first direct child with the given tag, or nil.
func (e *Element) Child(tag Tag) *Element {
	for _, c := range e.Children {
		if c.Tag == tag {
			return c
		}
	}
	return nil
}

// ChildrenWith returns all direct children with the given tag.
func (e *Element) ChildrenWith(tag Tag) []*Element {
	var out []*Element
	for _, c := range e.Children {
		if c.Tag == tag {
			out = append(out, c)
		}
	}
	return out
}

// ChildText returns the inline string of the first direct child with the given
// tag, or "" if absent.
func (e *Element) ChildText(tag Tag) string {
	if c := e.Child(tag); c != nil {
		return c.str
	}
	return ""
}
