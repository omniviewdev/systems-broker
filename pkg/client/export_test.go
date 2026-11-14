package client

// WindowsArgumentUnitsForTest exposes the allocation-free native argument counter.
func WindowsArgumentUnitsForTest(argument string) int {
	return windowsArgumentUnits(argument)
}

// ValidateWindowsBrokerCommandLineForTest checks a full executable-and-argv budget.
func ValidateWindowsBrokerCommandLineForTest(path string, args []string) error {
	return validateWindowsBrokerCommandLine(path, args)
}
