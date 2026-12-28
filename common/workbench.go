package common

import "os"

// This is an independent commercial instance. Its customers cannot use legacy
// API keys or the playground to bypass device-bound product authorization.
func WorkbenchProductOnly() bool { return os.Getenv("WORKBENCH_PRODUCT_ONLY") == "true" }
