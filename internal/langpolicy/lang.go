package langpolicy

import (
	"path/filepath"
	"strings"
)

// codeExt maps a file extension (no dot, lowercase) to a language token. Only
// general-purpose CODE languages appear here; config, markup, and data
// extensions are absent and classify as "" (not code, never a breach).
var codeExt = map[string]string{
	"go": "go",
	"py": "python", "pyi": "python",
	"ts": "typescript", "tsx": "typescript",
	"js": "javascript", "jsx": "javascript", "mjs": "javascript", "cjs": "javascript",
	"rs": "rust",
	"gd": "gdscript",
	"sh": "shell", "bash": "shell",
	"rb":  "ruby",
	"lua": "lua",
	"c":   "c", "h": "c",
	"cc": "cpp", "cpp": "cpp", "cxx": "cpp", "hpp": "cpp", "hh": "cpp",
	"java": "java",
	"kt":   "kotlin", "kts": "kotlin",
	"swift": "swift",
	"php":   "php",
}

// LanguageOf returns the language token for a path, or "" if the extension is
// not a code language.
func LanguageOf(path string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	return codeExt[ext]
}

// configBases are exact basenames that are tooling config, not code, even
// though their extension is a code language (JS/TS).
var configBases = map[string]bool{
	"next.config.js": true, "next.config.mjs": true, "next.config.ts": true,
	"jest.config.js": true, "jest.config.ts": true, "jest.config.mjs": true,
	"babel.config.js": true, "babel.config.cjs": true,
	"vite.config.js": true, "vite.config.ts": true, "vite.config.mjs": true,
	"vitest.config.js": true, "vitest.config.ts": true, "vitest.config.mjs": true,
	"rollup.config.js": true, "rollup.config.mjs": true, "rollup.config.ts": true,
	"webpack.config.js": true, "postcss.config.js": true, "postcss.config.cjs": true,
	"tailwind.config.js": true, "tailwind.config.ts": true,
	"eslint.config.js": true, "eslint.config.mjs": true, "eslint.config.cjs": true,
	"prettier.config.js": true, "prettier.config.cjs": true,
	"playwright.config.ts": true, "playwright.config.js": true,
	"commitlint.config.js": true, "commitlint.config.cjs": true,
}

// isConfigFile reports whether a path is a tooling config file that should not
// be treated as code — a JS/TS build or lint config. Without this, every
// TypeScript repo would false-flag its own eslint/next/vite config.
func isConfigFile(path string) bool {
	base := filepath.Base(path)
	if configBases[base] {
		return true
	}
	// .eslintrc.js / .eslintrc.cjs / .prettierrc.js and similar dot-rc configs.
	if strings.HasPrefix(base, ".") && strings.Contains(base, "rc.") {
		if strings.HasSuffix(base, ".js") || strings.HasSuffix(base, ".cjs") || strings.HasSuffix(base, ".mjs") {
			return true
		}
	}
	// Any *.config.{js,ts,mjs,cjs} not caught above (a general tooling-config shape).
	if strings.HasSuffix(base, ".config.js") || strings.HasSuffix(base, ".config.ts") ||
		strings.HasSuffix(base, ".config.mjs") || strings.HasSuffix(base, ".config.cjs") {
		return true
	}
	return false
}
