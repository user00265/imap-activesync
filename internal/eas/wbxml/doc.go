// Package wbxml implements the EAS dialect of WAP Binary XML (WBXML) as defined
// by [MS-ASWBXML]: a versioned header, code-page-switched tag tokens, inline
// (NUL-terminated) strings, and opaque data. Per the spec's processing rules,
// EAS does NOT use string tables, entities, processing instructions, or
// attribute encoding — so this implementation deliberately omits them.
//
// The token tables in tables.go are generated verbatim from the spec; see
// tools/genwbxml. Documents are modeled as an *Element tree built with Node /
// Text / Opaque / Empty and (de)serialized with Marshal / Unmarshal.
package wbxml
