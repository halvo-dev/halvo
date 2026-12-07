// This isolated, non-shipped module intentionally reaches GO-2022-1059.
package main

import "golang.org/x/text/language"

func main() { _, _, _ = language.ParseAcceptLanguage("en-US,en;q=0.9") }
