package ptpip_test

import (
	"fmt"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
)

func ExampleGUIDFromPairs() {
	g := ptpip.GUIDFromPairs(0x7766554433221100, 0x0000000000009988)
	fmt.Println(g.String())
	// Output: 00112233-4455-6677-8899-000000000000
}

func ExampleParseGUID() {
	g, err := ptpip.ParseGUID("0x7766554433221100-0x0000000000009988")
	fmt.Println(g == canon.DefaultGUID, err)
	// Output: true <nil>
}
