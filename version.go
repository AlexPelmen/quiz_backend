// Package quiz содержит версию сборки Music Quiz.
package quiz

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var version string

// Version возвращает версию, встроенную в бинарный файл.
func Version() string {
	return strings.TrimSpace(version)
}
