package main

import "fmt"

// MB is a constant, not a literal: allowed.
const MB = 1 << 20

func main() {
	fmt.Println("uplink 100 Mbit/s", MB)
	fmt.Println(`MBR partition`)
	_ = "kB"
}
