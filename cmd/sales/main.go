package main

import (
	"fmt"
	"os"

	"github.com/Woveln/erp-sales-ordering/internal/sales"
)

func main() {
	if err := sales.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}
