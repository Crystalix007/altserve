package main

import (
	"log"

	"github.com/michaelkuc6/alt-serve/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		log.Fatal(err)
	}
}
