package flags

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	optionNames    = regexp.MustCompile(`--?[A-Za-z0-9][A-Za-z0-9-]*`)
	optionFieldRE  = regexp.MustCompile(`^-{1,2}[A-Za-z][A-Za-z0-9-]*$`)
	optionStartRE  = regexp.MustCompile(`^-{1,2}[A-Za-z0-9]`)
	placeholderRE  = regexp.MustCompile(`(?:<([^>]+)>|\[([^\]]+)\]|\{([^}]+)\}|\b([A-Z][A-Z0-9_.-]*)\b)`)
	defaultRE      = regexp.MustCompile(`(?i)\(default:\s*([^)]*)\)`)
	envRE          = regexp.MustCompile(`(?i)\(env:\s*([A-Z][A-Z0-9_]+)\s*\)`)
	envTokenRE     = regexp.MustCompile(`\b(LLAMA_ARG_[A-Z0-9_]+)\b`)
	spacesRE       = regexp.MustCompile(`\s+`)
	versionRE      = regexp.MustCompile(`(?i)\b(b\d{3,})\b`)
	buildRE        = regexp.MustCompile(`(?i)\bbuild\s+(\d{3,})\b`)
	floatDefaultRE = regexp.MustCompile(`^-?\d+\.\d+`)
	sectionRE      = regexp.MustCompile(`^\s*-{2,}.*-{2,}\s*$`)
)

type helpEntry struct {
	indent      int
	option      string
	description []string
}

// continuationIndent is how far a continuation line must be indented past its
// option before it is treated as description text. Older help layouts listing
// long-only options at a deeper indent than short options stay below this
// threshold; wrapped descriptions in the current layout sit far to the right.
const continuationIndent = 8

// ParseHelp reads the option list from llama-server --help output. It accepts
// both indented help tables and current zero-indented output, and folds
// continuations into the option's description before extracting metadata.
func ParseHelp(text string, source CatalogSource) (*Catalog, error) {
	if source.Version == "" {
		source.Version = findVersion(text)
	}
	c := &Catalog{Source: source}
	seen := make(map[string]bool)
	var current *helpEntry
	flush := func() {
		if current == nil {
			return
		}
		flag, ok := parseHelpEntry(*current)
		current = nil
		if !ok || seen[flag.Name] {
			return
		}
		flag.Source = source
		seen[flag.Name] = true
		c.Flags = append(c.Flags, flag)
	}

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if sectionRE.MatchString(line) {
			flush()
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if current != nil && indent-current.indent >= continuationIndent {
			current.description = append(current.description, trimmed)
			continue
		}
		if option, description, ok := splitOptionLine(line); ok {
			flush()
			current = &helpEntry{indent: indent, option: option}
			if description != "" {
				current.description = append(current.description, description)
			}
			continue
		}
		if current != nil && indent > current.indent {
			current.description = append(current.description, trimmed)
			continue
		}
		flush()
	}
	flush()

	if len(c.Flags) == 0 {
		return nil, fmt.Errorf("no llama-server options found in help text")
	}
	Sort(c.Flags)
	return c, nil
}

// DetectVersion extracts a llama.cpp build tag such as b6000 or "build 12977"
// from help or version output. It returns an empty string when none is present.
func DetectVersion(text string) string {
	return findVersion(text)
}

func findVersion(text string) string {
	head := text
	if lines := strings.Split(text, "\n"); len(lines) > 8 {
		head = strings.Join(lines[:8], "\n")
	}
	if m := versionRE.FindStringSubmatch(head); len(m) == 2 {
		return m[1]
	}
	if m := buildRE.FindStringSubmatch(head); len(m) == 2 {
		return "b" + m[1]
	}
	return ""
}

func splitOptionLine(line string) (option, description string, ok bool) {
	body := strings.TrimLeft(line, " \t")
	if !optionStartRE.MatchString(body) {
		return "", "", false
	}
	boundary := descriptionBoundary(body)
	option, description = body, ""
	if boundary >= 0 {
		option = strings.TrimSpace(body[:boundary])
		description = strings.TrimSpace(body[boundary:])
	}
	if len(optionNames.FindAllString(option, -1)) == 0 {
		return "", "", false
	}
	return option, description, true
}

// descriptionBoundary finds the first run of two or more spaces that starts
// the description column. Alias lists use comma-plus-spaces, so those runs are
// skipped rather than mistaken for the description.
func descriptionBoundary(s string) int {
	runes := []rune(s)
	for i := 0; i < len(runes)-1; i++ {
		if runes[i] == '\t' {
			return i
		}
		if runes[i] != ' ' || runes[i+1] != ' ' {
			continue
		}
		j := i - 1
		for j >= 0 && runes[j] == ' ' {
			j--
		}
		if j >= 0 && runes[j] == ',' {
			for i+1 < len(runes) && runes[i+1] == ' ' {
				i++
			}
			continue
		}
		return i
	}
	return -1
}

func parseHelpEntry(e helpEntry) (Flag, bool) {
	spellings, valueSpec := parseOptionSpec(e.option)
	if len(spellings) == 0 {
		return Flag{}, false
	}

	name, aliases := "", make([]string, 0, len(spellings))
	for _, spelling := range spellings {
		n := Normalize(spelling)
		if n == "" {
			continue
		}
		if name == "" && strings.HasPrefix(spelling, "--") {
			name = n
			continue
		}
		aliases = append(aliases, n)
	}
	if name == "" {
		name = Normalize(spellings[0])
		aliases = aliases[1:]
	}
	if name == "" {
		return Flag{}, false
	}

	placeholder := firstPlaceholder(valueSpec)
	hasValue := valueSpec != ""
	rawDescription := cleanDescription(strings.Join(e.description, " "))
	defaultValue := ""
	if m := defaultRE.FindStringSubmatch(rawDescription); len(m) == 2 {
		defaultValue = strings.TrimSpace(m[1])
	}
	value := refineValue(inferValue(placeholder, hasValue), defaultValue)
	env := ""
	if m := envRE.FindStringSubmatch(rawDescription); len(m) == 2 {
		env = m[1]
	} else if m := envTokenRE.FindString(rawDescription); m != "" {
		env = m
	}
	description := stripDescriptionMetadata(rawDescription)

	return Flag{
		Name:        name,
		Aliases:     normalizeAliases(name, aliases),
		Value:       value,
		Description: description,
		Default:     defaultValue,
		Env:         env,
		Category:    inferCategory(name),
		Deprecated:  strings.Contains(strings.ToLower(rawDescription), "has been removed"),
	}, true
}

// parseOptionSpec separates leading option spellings from the value portion of
// an option column. Value lists can contain hyphens, so only tokens that start
// with a dash and look like option names are treated as aliases.
func parseOptionSpec(option string) (spellings []string, valueSpec string) {
	fields := strings.FieldsFunc(option, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	for i, field := range fields {
		if !optionFieldRE.MatchString(field) {
			return spellings, strings.Join(fields[i:], " ")
		}
		spellings = append(spellings, field)
	}
	return spellings, ""
}

func firstPlaceholder(valueSpec string) string {
	for _, group := range placeholderRE.FindAllStringSubmatch(valueSpec, -1) {
		for _, candidate := range group[1:] {
			if candidate != "" {
				return candidate
			}
		}
	}
	return ""
}

func cleanDescription(s string) string {
	return strings.TrimSpace(spacesRE.ReplaceAllString(s, " "))
}

func stripDescriptionMetadata(s string) string {
	s = defaultRE.ReplaceAllString(s, "")
	s = envRE.ReplaceAllString(s, "")
	s = strings.TrimSpace(spacesRE.ReplaceAllString(s, " "))
	s = strings.TrimRight(s, " ,;")
	if s == "" {
		return "llama-server option"
	}
	return s
}

func inferValue(placeholder string, hasValue bool) string {
	if placeholder == "" {
		if hasValue {
			return ValueString
		}
		return ValueNone
	}
	p := strings.ToUpper(strings.TrimSpace(placeholder))
	switch {
	case strings.Contains(p, "FILE"), strings.Contains(p, "FNAME"), strings.Contains(p, "PATH"),
		strings.Contains(p, "DIR"):
		return ValuePath
	case p == "BOOL", p == "TRUEFALSE":
		return ValueBool
	case strings.ContainsAny(p, "|{}[]"):
		return ValueString
	case p == "F", p == "P", strings.Contains(p, "FLOAT"), strings.Contains(p, "REAL"),
		strings.Contains(p, "PROBABILITY"), strings.Contains(p, "SIMILARITY"),
		strings.Contains(p, "FACTOR"), strings.Contains(p, "SCALE"),
		strings.Contains(p, "MULTIPLIER"), p == "TEMP", strings.Contains(p, "TEMPERATURE"),
		strings.Contains(p, "ETA"), strings.Contains(p, "TAU"):
		return ValueFloat
	case p == "N", strings.HasPrefix(p, "N0"), p == "NUM", p == "INDEX", p == "PORT",
		p == "SEED", p == "SECONDS", p == "COUNT", p == "STEP", p == "HITS",
		strings.Contains(p, "SIZE"), strings.Contains(p, "LAYERS"), strings.Contains(p, "MAX"),
		strings.Contains(p, "MIN"), strings.Contains(p, "MIB"), strings.Contains(p, "TOKENS"),
		strings.Contains(p, "INTERVAL"), strings.Contains(p, "LENGTH"), strings.Contains(p, "BUDGET"):
		return ValueInt
	default:
		return ValueString
	}
}

// refineValue uses documented defaults to catch options whose placeholder is
// generic ("N") but whose values are fractional, such as sampling parameters.
func refineValue(value, defaultValue string) string {
	if value == ValueInt && floatDefaultRE.MatchString(strings.TrimSpace(defaultValue)) {
		return ValueFloat
	}
	return value
}

func inferCategory(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "spec-"), strings.HasPrefix(lower, "draft"),
		strings.Contains(lower, "speculative"):
		return "speculative"
	case strings.Contains(lower, "models-"), strings.Contains(lower, "router"), strings.Contains(lower, "fit"),
		strings.Contains(lower, "sleep"):
		return "router"
	case strings.Contains(lower, "mmproj"), strings.Contains(lower, "mtmd"), strings.Contains(lower, "image-"),
		strings.Contains(lower, "video-"), strings.Contains(lower, "tts"), strings.Contains(lower, "audio"):
		return "multimodal"
	case strings.Contains(lower, "chat-template"), strings.Contains(lower, "jinja"),
		strings.Contains(lower, "reasoning"), strings.Contains(lower, "chat-parsing"),
		strings.Contains(lower, "prefill-assistant"), strings.Contains(lower, "grammar"),
		strings.Contains(lower, "json-schema"):
		return "templating"
	case strings.Contains(lower, "log"), strings.Contains(lower, "verbose"), lower == "offline":
		return "logging"
	case strings.Contains(lower, "gpu"), strings.Contains(lower, "cpu-moe"), strings.Contains(lower, "n-cpu"),
		strings.Contains(lower, "offload"), strings.Contains(lower, "moe-cache"),
		strings.Contains(lower, "tensor-split"), strings.Contains(lower, "split-mode"),
		strings.Contains(lower, "main-gpu"), strings.Contains(lower, "device"):
		return "offload"
	case strings.Contains(lower, "cache"), strings.Contains(lower, "flash"), strings.Contains(lower, "kv"),
		strings.Contains(lower, "swa"):
		return "cache"
	case strings.Contains(lower, "thread"), strings.Contains(lower, "batch"), strings.Contains(lower, "parallel"),
		strings.Contains(lower, "cpu-mask"), strings.Contains(lower, "cpu-range"), strings.Contains(lower, "prio"),
		strings.Contains(lower, "poll"), strings.Contains(lower, "numa"),
		strings.Contains(lower, "backend-sampling"):
		return "performance"
	case strings.Contains(lower, "ctx"), strings.Contains(lower, "context"), lower == "predict", lower == "keep",
		strings.Contains(lower, "checkpoint"):
		return "context"
	case strings.Contains(lower, "model"), lower == "alias", lower == "path", strings.Contains(lower, "lora"),
		lower == "shard", lower == "ple", strings.Contains(lower, "control-vector"):
		return "model"
	case strings.Contains(lower, "temp"), strings.Contains(lower, "top-"), strings.Contains(lower, "min-p"),
		strings.Contains(lower, "penalty"), strings.Contains(lower, "mirostat"), strings.Contains(lower, "seed"),
		strings.Contains(lower, "typical"), strings.Contains(lower, "sampl"), strings.Contains(lower, "dry-"),
		strings.Contains(lower, "xtc-"), strings.Contains(lower, "dynatemp"), strings.Contains(lower, "adaptive"),
		strings.Contains(lower, "logit-bias"):
		return "sampling"
	case strings.Contains(lower, "host"), strings.Contains(lower, "port"), strings.Contains(lower, "api-"),
		strings.Contains(lower, "endpoint"), strings.Contains(lower, "metrics"), strings.Contains(lower, "timeout"),
		strings.Contains(lower, "cors"), strings.Contains(lower, "ssl-"), strings.Contains(lower, "ui"),
		strings.Contains(lower, "webui"), strings.Contains(lower, "tools"), strings.Contains(lower, "mcp"),
		strings.Contains(lower, "agent"), strings.Contains(lower, "connect"), strings.Contains(lower, "embedding"),
		strings.Contains(lower, "rerank"), strings.Contains(lower, "slots"), strings.Contains(lower, "props"),
		strings.Contains(lower, "media"):
		return "server"
	default:
		return "general"
	}
}
