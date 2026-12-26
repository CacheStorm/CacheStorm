//go:build ignore

// gen-command-specs regenerates internal/command/redis_command_specs.go and
// internal/command/redis_command_data.go from a real Redis: it starts
// redis:7.4 in Docker, reads COMMAND and COMMAND DOCS over RESP3 and writes
// the arity/flags/key/category table plus the RESP3 COMMAND INFO entries and
// the facts of the COMMAND DOCS entries (see factsOf). It takes over none of
// Redis' texts: a new command needs its sentence in command_summaries.go.
// Commands CacheStorm implements from later Redis
// releases are taken from redis:8.0 (redis8Commands) or redis:8.2
// (redis82Commands, which also holds commands 8.2 gave new options). The
// commands of the modules Redis 8.12 bundles (search, JSON, time series,
// probabilistic) go to internal/command/redis_module_commands.go; -modules
// regenerates only that file.
//
//	go run scripts/gen-command-specs.go [-modules]
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"net"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	redis74Image = "redis:7.4"
	redis8Image  = "redis:8.0-alpine"
	moduleImage  = "redis:8.12.0"
	coreImage82  = "redis:8.2"
	outDir       = "internal/command"
)

// redis8Commands are Redis 8 commands CacheStorm implements; their entries
// come from Redis 8.0 because Redis 7.4 does not have them.
var redis8Commands = []string{"hgetdel", "hgetex", "hsetex"}

// redis82Commands come from Redis 8.2: XDELEX, XACKDEL and CLUSTER
// SLOT-STATS are new in it, and it gave BITOP, XADD and XTRIM new options.
var redis82Commands = []string{"bitop", "cluster", "xackdel", "xadd", "xdelex", "xtrim"}

// The commands of later Redis releases (SET, DELEX, DIGEST and MSETEX from
// Redis 8.4, HOTKEYS from 8.6, INCREX from 8.8, LMOVEM, BLMOVEM, SUNIONCARD and
// SDIFFCARD from 8.10, and those after them) are not in these images: running
// this generator drops their entries, so keep them from the files as they were.

type val struct {
	kind  byte
	str   string
	num   int64
	items []*val
	raw   []byte
}

type parser struct {
	r   *bufio.Reader
	buf bytes.Buffer
}

func (p *parser) line() (string, error) {
	s, err := p.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	p.buf.WriteString(s)
	return strings.TrimSuffix(s, "\r\n"), nil
}

func (p *parser) value() (*val, error) {
	start := p.buf.Len()
	l, err := p.line()
	if err != nil {
		return nil, err
	}
	if l == "" {
		return nil, errors.New("empty line")
	}
	v := &val{kind: l[0]}
	body := l[1:]
	switch v.kind {
	case '+', '-':
		v.str = body
	case ':':
		v.num, err = strconv.ParseInt(body, 10, 64)
	case '_':
	case '$':
		n, _ := strconv.Atoi(body)
		if n >= 0 {
			b := make([]byte, n+2)
			if _, err = ioReadFull(p.r, b); err != nil {
				return nil, err
			}
			p.buf.Write(b)
			v.str = string(b[:n])
		}
	case '*', '~', '%':
		n, _ := strconv.Atoi(body)
		if v.kind == '%' {
			n *= 2
		}
		for i := 0; i < n; i++ {
			it, err := p.value()
			if err != nil {
				return nil, err
			}
			v.items = append(v.items, it)
		}
	default:
		return nil, fmt.Errorf("unexpected type %q", v.kind)
	}
	v.raw = append([]byte(nil), p.buf.Bytes()[start:]...)
	return v, err
}

func ioReadFull(r *bufio.Reader, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := r.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

type dump struct {
	info map[string]*val
	docs map[string]*val
}

func startRedis(image string) (addr string, stop func(), err error) {
	out, err := exec.Command("docker", "run", "-d", "--rm", "-p", "127.0.0.1::6379", image).Output()
	if err != nil {
		return "", nil, fmt.Errorf("docker run %s: %w", image, err)
	}
	id := strings.TrimSpace(string(out))
	stop = func() { _ = exec.Command("docker", "stop", "-t", "0", id).Run() }
	port, err := exec.Command("docker", "port", id, "6379/tcp").Output()
	if err != nil {
		stop()
		return "", nil, err
	}
	first := strings.SplitN(strings.TrimSpace(string(port)), "\n", 2)[0]
	return first, stop, nil
}

func fetch(image string) (*dump, error) {
	addr, stop, err := startRedis(image)
	if err != nil {
		return nil, err
	}
	defer stop()
	var conn net.Conn
	var p *parser
	var call func(args ...string) (*val, error)
	// A module image accepts connections before it is ready and may drop
	// them, so the HELLO is retried on a new connection.
	for i := 0; ; i++ {
		if conn != nil {
			conn.Close()
		}
		if conn, err = net.Dial("tcp", addr); err != nil {
			if i == 100 {
				return nil, err
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		p = &parser{r: bufio.NewReaderSize(conn, 1<<20)}
		c := conn
		call = func(args ...string) (*val, error) {
			var b strings.Builder
			fmt.Fprintf(&b, "*%d\r\n", len(args))
			for _, a := range args {
				fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
			}
			if _, err := c.Write([]byte(b.String())); err != nil {
				return nil, err
			}
			p.buf.Reset()
			return p.value()
		}
		v, err := call("HELLO", "3")
		if err == nil && v.kind == '%' {
			break
		}
		if i == 100 {
			return nil, fmt.Errorf("%s did not answer HELLO: %v", image, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	defer conn.Close()
	d := &dump{info: map[string]*val{}, docs: map[string]*val{}}
	info, err := call("COMMAND")
	if err != nil {
		return nil, err
	}
	for _, e := range info.items {
		d.info[e.items[0].str] = e
	}
	docs, err := call("COMMAND", "DOCS")
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(docs.items); i += 2 {
		d.docs[docs.items[i].str] = docs.items[i+1]
	}
	return d, nil
}

func strs(v *val, trimAt bool) []string {
	out := make([]string, 0, len(v.items))
	for _, it := range v.items {
		s := it.str
		if trimAt {
			s = strings.TrimPrefix(s, "@")
		}
		out = append(out, s)
	}
	return out
}

func goStrings(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = strconv.Quote(s)
	}
	return "[]string{" + strings.Join(q, ", ") + "}"
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-modules" {
		d, err := fetch(moduleImage)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		writeModuleCommands(d)
		return
	}
	d74, err := fetch(redis74Image)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	d8, err := fetch(redis8Image)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	d82, err := fetch(coreImage82)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	dmod, err := fetch(moduleImage)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for image, later := range map[string]struct {
		d     *dump
		names []string
	}{redis8Image: {d8, redis8Commands}, coreImage82: {d82, redis82Commands}} {
		for _, name := range later.names {
			if later.d.info[name] == nil || later.d.docs[name] == nil {
				fmt.Fprintf(os.Stderr, "%s missing from %s\n", name, image)
				os.Exit(1)
			}
			d74.info[name], d74.docs[name] = later.d.info[name], later.d.docs[name]
		}
	}
	names := make([]string, 0, len(d74.info))
	for n := range d74.info {
		names = append(names, n)
	}
	sort.Strings(names)

	var specs, subs, data bytes.Buffer
	specs.WriteString("package command\n\n// Code generated by scripts/gen-command-specs.go from the COMMAND reply of Redis 7.4; DO NOT EDIT.\n\n")
	specs.WriteString("// redisNativeCommandSpecs holds the arity, flags, key positions and ACL categories\n// Redis reports for its own commands. Arity follows Redis: a positive value is\n// an exact argument count including the command name, a negative value a\n// minimum.\nvar redisNativeCommandSpecs = map[string]commandSpec{\n")
	subs.WriteString("// redisSubcommandCategories holds the ACL categories of each subcommand of a\n// container command, keyed as \"CONTAINER|SUBCOMMAND\".\nvar redisSubcommandCategories = map[string][]string{\n")
	var subNames []string
	subCats := map[string][]string{}
	for _, n := range names {
		e := d74.info[n]
		fmt.Fprintf(&specs, "\t%q: {Arity: %d, Flags: %s, FirstKey: %d, LastKey: %d, KeyStep: %d, Categories: %s},\n",
			strings.ToUpper(n), e.items[1].num, goStrings(strs(e.items[2], false)), e.items[3].num, e.items[4].num, e.items[5].num,
			goStrings(strs(e.items[6], true)))
		for _, s := range e.items[9].items {
			up := strings.ToUpper(s.items[0].str)
			subNames = append(subNames, up)
			subCats[up] = strs(s.items[6], true)
		}
	}
	sort.Strings(subNames)
	for _, s := range subNames {
		fmt.Fprintf(&subs, "\t%q: %s,\n", s, strings.TrimPrefix(goStrings(subCats[s]), "[]string"))
	}
	specs.WriteString("}\n\n")
	subs.WriteString("}\n")
	specs.Write(subs.Bytes())

	data.WriteString("package command\n\n// Code generated by scripts/gen-command-specs.go from Redis 7.4; DO NOT EDIT.\n\n")
	data.WriteString("// redisCommandInfoRESP3 holds each command's COMMAND INFO entry, with its\n// subcommands, as Redis encodes it over RESP3.\nvar redisCommandInfoRESP3 = map[string]string{\n")
	for _, n := range names {
		fmt.Fprintf(&data, "\t%q: %s,\n", n, strconv.Quote(factsOf(d74.info[n])))
	}
	data.WriteString("}\n\n// redisCommandDocsRESP3 holds the facts of each command's COMMAND DOCS entry\n// over RESP3: since when, its group and its syntax. The words are in\n// command_summaries.go.\nvar redisCommandDocsRESP3 = map[string]string{\n")
	for _, n := range names {
		doc := d74.docs[n]
		if doc == nil {
			continue
		}
		fmt.Fprintf(&data, "\t%q: %s,\n", n, strconv.Quote(factsOf(doc)))
	}
	data.WriteString("}\n")

	for file, b := range map[string][]byte{"redis_command_specs.go": specs.Bytes(), "redis_command_data.go": data.Bytes()} {
		src, err := format.Source(b)
		if err != nil {
			fmt.Fprintln(os.Stderr, file, err)
			os.Exit(1)
		}
		if err := os.WriteFile(outDir+"/"+file, src, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Printf("%d commands, %d subcommands\n", len(names), len(subNames))
	writeModuleCommands(dmod)
}

// factsOf encodes a COMMAND INFO or COMMAND DOCS entry without what Redis
// wrote in words: the summary, the history, what replaces the command, the
// notes of key specifications, and of the complexity all but the formula it
// begins with.
func factsOf(v *val) string {
	switch v.kind {
	case '*', '~':
		s := fmt.Sprintf("%c%d\r\n", v.kind, len(v.items))
		for _, item := range v.items {
			s += factsOf(item)
		}
		return s
	case '%':
		s, n := "", 0
		for i := 0; i+1 < len(v.items); i += 2 {
			key, value := v.items[i], v.items[i+1]
			switch key.str {
			case "summary", "history", "replaced_by", "notes":
				continue
			case "complexity":
				formula := formulaRE.FindString(value.str)
				if formula == "" {
					continue
				}
				value = &val{raw: fmt.Appendf(nil, "$%d\r\n%s\r\n", len(formula), formula)}
			}
			s += string(key.raw) + factsOf(value)
			n++
		}
		return fmt.Sprintf("%%%d\r\n", n) + s
	}
	return string(v.raw)
}

// formulaRE matches O(...) with up to two levels of brackets inside, and sums
// and products of such.
var formulaRE = regexp.MustCompile(`^O\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\)(?: ?[+*] ?O\((?:[^()]|\((?:[^()]|\([^()]*\))*\))*\))*`)

// writeModuleCommands writes the COMMAND INFO and COMMAND DOCS entries of
// the module commands of Redis 8.12, with each command's module.
func writeModuleCommands(d *dump) {
	var names []string
	modules := map[string]string{}
	for name, doc := range d.docs {
		var group, module string
		for i := 0; i+1 < len(doc.items); i += 2 {
			switch doc.items[i].str {
			case "group":
				group = doc.items[i+1].str
			case "module":
				module = doc.items[i+1].str
			}
		}
		if group == "module" && module != "" && d.info[name] != nil {
			names = append(names, name)
			modules[name] = module
		}
	}
	sort.Strings(names)
	var b bytes.Buffer
	b.WriteString("package command\n\n// Code generated by scripts/gen-command-specs.go from Redis 8.12; DO NOT EDIT.\n\n")
	b.WriteString("// redisModuleCommands holds the COMMAND INFO entries Redis 8.12 gives the\n// commands of its bundled modules and the facts of their COMMAND DOCS entries,\n// as RESP3, by lower-case name. The words are in command_summaries.go.\nvar redisModuleCommands = map[string]moduleCommandData{\n")
	for _, n := range names {
		fmt.Fprintf(&b, "\t%q: {module: %q, info: %s, docs: %s},\n", strings.ToLower(n), modules[n],
			strconv.Quote(factsOf(d.info[n])), strconv.Quote(factsOf(d.docs[n])))
	}
	b.WriteString("}\n")
	src, err := format.Source(b.Bytes())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(outDir+"/redis_module_commands.go", src, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%d module commands\n", len(names))
}
