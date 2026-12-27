package main

import (
	bashG "github.com/alexaandru/go-sitter-forest/bash"
	cSharpG "github.com/alexaandru/go-sitter-forest/c_sharp"
	kotlinG "github.com/alexaandru/go-sitter-forest/kotlin"
	luaG "github.com/alexaandru/go-sitter-forest/lua"
	phpG "github.com/alexaandru/go-sitter-forest/php"
	rustG "github.com/alexaandru/go-sitter-forest/rust"
	sqlG "github.com/alexaandru/go-sitter-forest/sql"
	tsxG "github.com/alexaandru/go-sitter-forest/tsx"
	typescriptG "github.com/alexaandru/go-sitter-forest/typescript"
	verilogG "github.com/alexaandru/go-sitter-forest/verilog"
	vhdlG "github.com/alexaandru/go-sitter-forest/vhdl"
	zigG "github.com/alexaandru/go-sitter-forest/zig"
	swiftG "github.com/tree-sitter/tree-sitter-swift/bindings/go"
	"unsafe"
)

const (
	typescriptLang family = 20 + iota
	tsxLang
	rustLang
	cSharpLang
	phpLang
	swiftLang
	kotlinLang
	luaLang
	bashLang
	sqlLang
	zigLang
	verilogLang
	vhdlLang
)

var extra = map[family]unsafe.Pointer{
	swiftLang:      swiftG.Language(),
	typescriptLang: typescriptG.GetLanguage(),
	tsxLang:        tsxG.GetLanguage(),
	rustLang:       rustG.GetLanguage(),
	cSharpLang:     cSharpG.GetLanguage(),
	phpLang:        phpG.GetLanguage(),
	kotlinLang:     kotlinG.GetLanguage(),
	luaLang:        luaG.GetLanguage(),
	bashLang:       bashG.GetLanguage(),
	sqlLang:        sqlG.GetLanguage(),
	zigLang:        zigG.GetLanguage(),
	verilogLang:    verilogG.GetLanguage(),
	vhdlLang:       vhdlG.GetLanguage(),
}
var extensions = map[string]family{
	".ts":    typescriptLang,
	".tsx":   tsxLang,
	".rs":    rustLang,
	".cs":    cSharpLang,
	".php":   phpLang,
	".swift": swiftLang,
	".kt":    kotlinLang,
	".lua":   luaLang,
	".sh":    bashLang,
	".sql":   sqlLang,
	".zig":   zigLang,
	".sv":    verilogLang,
	".vhd":   vhdlLang,
	".bash":  bashLang,
	".ksh":   bashLang,
	".kts":   kotlinLang,
	".v":     verilogLang,
	".vh":    verilogLang,
	".vhdl":  vhdlLang,
	".svh":   verilogLang,
	".mts":   typescriptLang,
	".cts":   typescriptLang,
}
