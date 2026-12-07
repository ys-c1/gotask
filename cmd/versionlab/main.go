// Command versionlab 运行“并行解析版本窗口”实验台。
//
//	go run ./cmd/versionlab [flags]
//	go run ./cmd/gotask version-window [flags]
package main

import (
	"os"

	"gotask/internal/versionwindow"
)

func main() {
	os.Exit(versionwindow.CLI(os.Args[1:]))
}
