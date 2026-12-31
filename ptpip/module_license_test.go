package ptpip_test

import (
	"os"
	"testing"
)

func TestModuleShipsLicenseAndNotices(t *testing.T) {
	// Nested module zips only include files inside ptpip/, so notices must live here.
	for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.md", "LICENSES/Apache-2.0.txt"} {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("missing module distribution file %s: %v", name, err)
		}
	}
}
