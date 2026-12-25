Split the counters and add flags

Move CountWords into a new file count.go and add CountLines(text string) int and CountChars(text string) int there, with tests in count_test.go. A last line without a newline counts as a line, and empty text has none. CountChars counts characters, not bytes. Add -l (print the line count) and -c (print the character count) flags to the CLI in main.go. Keep go test passing.
