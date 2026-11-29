package main

import "testing"

// TestFolderLaunchCommand chooses the native folder opener for each supported desktop system.
func TestFolderLaunchCommand(t *testing.T) {
	// Define the expected executable and arguments without launching an external program.
	tests := []struct {
		name            string
		operatingSystem string
		wantProgram     string
		wantArgument    string
		wantError       bool
	}{
		{name: "Windows Explorer", operatingSystem: "windows", wantProgram: "explorer.exe", wantArgument: `C:\\FileSync\\Synced Files`},
		{name: "macOS Finder", operatingSystem: "darwin", wantProgram: "open", wantArgument: "/tmp/Synced Files"},
		{name: "Linux desktop opener", operatingSystem: "linux", wantProgram: "xdg-open", wantArgument: "/tmp/Synced Files"},
		{name: "unsupported system", operatingSystem: "plan9", wantError: true},
	}

	// Verify every operating-system choice independently.
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			// Request the native command for the test platform and folder.
			program, arguments, commandError := folderLaunchCommand(testCase.operatingSystem, testCase.wantArgument)
			// Confirm unsupported platforms return an explanatory error.
			if testCase.wantError {
				if commandError == nil {
					t.Fatal("expected an unsupported-platform error")
				}
				return
			}
			// Stop when a supported platform unexpectedly cannot choose a command.
			if commandError != nil {
				t.Fatalf("folderLaunchCommand returned an error: %v", commandError)
			}
			// Check the operating system opener name.
			if program != testCase.wantProgram {
				t.Errorf("program = %q; want %q", program, testCase.wantProgram)
			}
			// Check that the folder is passed as one literal argument.
			if len(arguments) != 1 || arguments[0] != testCase.wantArgument {
				t.Errorf("arguments = %#v; want %#v", arguments, []string{testCase.wantArgument})
			}
		})
	}
}
