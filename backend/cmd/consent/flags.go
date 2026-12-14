package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// flags is a flag set whose defaults come from the environment: --db-url reads CONSENT_DB_URL.
type flags struct {
	*flag.FlagSet
	positional string
	envErr     error // first malformed environment default, reported by parse
	names      []string
}

func newFlags(name, positional, summary string, out io.Writer) *flags {
	fs := flag.NewFlagSet("consent "+name, flag.ContinueOnError)
	fs.SetOutput(out)
	f := &flags{FlagSet: fs, positional: positional}
	fs.Usage = func() {
		fmt.Fprintf(out, "Usage: consent %s [flags]%s\n\n%s\n\nFlags:\n", name, strings.TrimRight(" "+positional, " "), summary)
		fs.PrintDefaults()
	}
	return f
}

func envName(flagName string) string {
	return "CONSENT_" + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// str declares a string flag whose default is the environment variable, else def.
func (f *flags) str(name, def, usage string) *string {
	if v, ok := os.LookupEnv(envName(name)); ok {
		def = v
	}
	f.names = append(f.names, name)
	return f.String(name, def, usage+" (env "+envName(name)+")")
}

// envValue returns the parsed environment default of flag name, or def.
func envValue[T any](f *flags, name string, def T, parse func(string) (T, error)) T {
	f.names = append(f.names, name)
	raw, ok := os.LookupEnv(envName(name))
	if !ok {
		return def
	}
	v, err := parse(raw)
	if err != nil && f.envErr == nil {
		f.envErr = fmt.Errorf("%s=%q: %w", envName(name), raw, err)
	}
	if err != nil {
		return def
	}
	return v
}

// dur declares a duration flag with an environment default.
func (f *flags) dur(name string, def time.Duration, usage string) *time.Duration {
	return f.Duration(name, envValue(f, name, def, time.ParseDuration), usage+" (env "+envName(name)+")")
}

// num declares an integer flag with an environment default.
func (f *flags) num(name string, def int, usage string) *int {
	return f.Int(name, envValue(f, name, def, strconv.Atoi), usage+" (env "+envName(name)+")")
}

// float declares a float flag with an environment default.
func (f *flags) float(name string, def float64, usage string) *float64 {
	return f.Float64(name, envValue(f, name, def, func(s string) (float64, error) { return strconv.ParseFloat(s, 64) }), usage+" (env "+envName(name)+")")
}

// toggle declares a boolean flag with an environment default.
func (f *flags) toggle(name string, def bool, usage string) *bool {
	return f.Bool(name, envValue(f, name, def, strconv.ParseBool), usage+" (env "+envName(name)+")")
}

// parse reads args and returns the positional arguments, which may come before or after the
// flags, so "consent evidence export CUST-1 --server URL" works.
func (f *flags) parse(args []string, want int) ([]string, error) {
	if f.envErr != nil {
		return nil, f.envErr
	}
	var pos []string
	for {
		if err := f.Parse(args); err != nil {
			return nil, err
		}
		args = f.Args()
		if len(args) == 0 {
			break
		}
		pos, args = append(pos, args[0]), args[1:]
	}
	if len(pos) != want {
		f.Usage()
		return nil, fmt.Errorf("want %d argument(s), got %d", want, len(pos))
	}
	return pos, nil
}
