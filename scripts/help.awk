# Generate `make help` from annotations in the makefiles:
#   ##@ Section title|color|key starts (or reopens) a section; color is green, yellow or red,
#                               and key is its name in `make help-<key>` (first declaration only)
#   target: prereqs ## text     documents a target; @GO@ @NODE@ @BIN@ expand to the
#                               Go version, Node version and binary directory,
#                               @SUITES@ to the test VM's suites
#   $(list): ... ## name: text  documents a rule for a list of targets under one name
# A target only other targets, the workflows or scripts/lanes.sh run has a
# plain `# text` comment in place of `## text` and is not listed.
# Sections print in the order they are first declared (the root Makefile
# declares the order); entries print in makefile order within their section.
# Required -v: blue cyan green yellow red reset go node bin suites common full only
# Without full, only the targets named in the space-separated `common` list print.
# With only, every target of the section with that key prints and nothing else.
BEGIN {
	FS = "\n"
	n = split(common, names, " ")
	for (i = 1; i <= n; i++) wanted[names[i]] = 1
}
FNR == 1 { section = "" }
/^##@ / {
	split(substr($0, 5), part, "|")
	section = part[1]
	if (!(section in color)) {
		order[++count] = section
		color[section] = part[2]
		key[section] = part[3]
		keys = keys " " part[3]
	}
	next
}
section != "" && /^[A-Za-z0-9_$()<>.-]+:[^#]*## / {
	at = index($0, "## ")
	name = substr($0, 1, index($0, ":") - 1)
	text = substr($0, at + 3)
	if (name ~ /^\$\(/) {
		name = substr(text, 1, index(text, ": ") - 1)
		text = substr(text, index(text, ": ") + 2)
	}
	gsub("@GO@", go, text)
	gsub("@NODE@", node, text)
	gsub("@BIN@", bin, text)
	gsub("@SUITES@", suites, text)
	total++
	if (only != "" ? key[section] != only : !full && !(name in wanted)) next
	entries[section] = entries[section] sprintf("%s    make %-34s%s %s\n", hue(color[section]), name, reset, text)
}
function hue(name) {
	return name == "red" ? red : name == "yellow" ? yellow : green
}
END {
	if (only != "" && index(keys " ", " " only " ") == 0) {
		printf "no help group '%s' (the groups:%s)\n", only, keys > "/dev/stderr"
		exit 1
	}
	for (i = 1; i <= count; i++) {
		if (entries[order[i]] != "") printf "\n%s  %s%s\n%s", cyan, order[i], reset, entries[order[i]]
	}
	if (only != "") exit
	if (!full) printf "\n%s  make help-full%s lists all %d targets\n", cyan, reset, total
	printf "%s  make help-<group>%s lists one group:%s\n", cyan, reset, keys
}
