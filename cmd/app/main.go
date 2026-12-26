package main

import (
	"os"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/process"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "probe" {
		os.Exit(process.RunProbe(os.Args[2:]))
	}
	process.Main("app")
}
