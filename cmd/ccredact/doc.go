// Command ccredact redacts string values in newline-delimited JSON.
//
//	ccredact [-rules FILE] [-check | -test]
//
// By default ccredact reads one JSON value per line from standard input and
// writes each redacted value on a line of standard output. It rejects malformed
// lines and duplicate object keys, and accepts a final value without a newline.
// It prints the number of replacements for each matching rule on standard
// error. In an ordered stream of cc entries, it also withholds tool results
// for matching file reads and commands.
//
// The -rules flag adds rules from FILE to the built-in rules. See package
// ccredact for the rule format. The -test flag validates the rules and their
// examples without reading input. The -check flag reads the input and reports
// counts without writing redacted records. It exits with status 1 on any match.
package main
