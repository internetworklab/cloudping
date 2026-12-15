package utils

import (
	"bufio"
	"bytes"
	"log"
	"strings"
	"time"
)

const KeyHEAD = "HEAD"
const KeyTags = "tags"
const KeyBranch = "branch"
const KeyBuildDate = "buildDate"

// Optional build-time overrides. Set them with -ldflags -X when Git metadata
// or a pre-generated .version.txt is unavailable.
var (
	BuildHEAD   string
	BuildTags   string
	BuildBranch string
	BuildDate   string
)

type BuildVersion struct {
	raw       []byte              `json:"-"`
	data      map[string][]string `json:"-"`
	HEAD      *string             `json:"HEAD,omitempty"`
	Tags      []string            `json:"tags,omitempty"`
	Branch    *string             `json:"branch,omitempty"`
	BuildDate *time.Time          `json:"buildDate,omitempty"`
}

// Raw returns a copy of the effective build metadata, including any
// -ldflags -X overrides applied by NewBuildVersion.
func (bv *BuildVersion) Raw() []byte {
	if bv == nil {
		return nil
	}
	raw := make([]byte, len(bv.raw))
	copy(raw, bv.raw)
	return raw
}

func NewBuildVersion(rawText []byte) (*BuildVersion, error) {

	bv := new(BuildVersion)
	bv.raw = make([]byte, len(rawText))
	copy(bv.raw, rawText)

	bv.data = make(map[string][]string)
	scanner := bufio.NewScanner(bytes.NewReader(rawText))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		parts := strings.Split(line, ":")
		if len(parts) < 2 {
			log.Printf("skipping line: %s", line)
			continue
		}
		key := parts[0]
		vals := strings.Split(strings.TrimSpace(line[len(key)+1:]), " ")
		for _, val := range vals {
			val = strings.TrimSpace(val)
			if val == "" {
				continue
			}
			bv.data[key] = append(bv.data[key], val)
		}
	}

	injected := false
	for _, override := range []struct {
		key   string
		value string
	}{
		{key: KeyHEAD, value: BuildHEAD},
		{key: KeyTags, value: BuildTags},
		{key: KeyBranch, value: BuildBranch},
		{key: KeyBuildDate, value: BuildDate},
	} {
		if value := strings.TrimSpace(override.value); value != "" {
			bv.data[override.key] = strings.Fields(value)
			injected = true
		}
	}

	if headStrs, ok := bv.data[KeyHEAD]; ok && len(headStrs) > 0 {
		headStr := strings.TrimSpace(headStrs[0])
		bv.HEAD = &headStr
	}

	if tagsStrs, ok := bv.data[KeyTags]; ok && len(tagsStrs) > 0 {
		bv.Tags = make([]string, len(tagsStrs))
		for i, tagsStr := range tagsStrs {
			bv.Tags[i] = strings.TrimSpace(tagsStr)
		}
	}

	if branchStrs, ok := bv.data[KeyBranch]; ok && len(branchStrs) > 0 {
		branchStr := strings.TrimSpace(branchStrs[0])
		bv.Branch = &branchStr
	}

	if buildDateStrs, ok := bv.data[KeyBuildDate]; ok && len(buildDateStrs) > 0 {
		buildDateStr := strings.TrimSpace(buildDateStrs[0])
		buildDate, err := time.Parse(time.RFC3339, buildDateStr)
		if err != nil {
			log.Printf("failed to parse build date: %s", buildDateStr)
		} else if !buildDate.IsZero() {
			bv.BuildDate = &buildDate
		}
	}

	if err := scanner.Err(); err != nil {
		log.Printf("failed to scan build version: %v", err)
		return nil, err
	}
	if injected {
		bv.raw = marshalBuildVersionData(bv.data)
	}

	return bv, nil
}

func marshalBuildVersionData(data map[string][]string) []byte {
	var raw strings.Builder
	for _, key := range []string{KeyHEAD, KeyTags, KeyBranch, KeyBuildDate} {
		values, ok := data[key]
		if !ok {
			continue
		}
		raw.WriteString(key)
		raw.WriteString(": ")
		raw.WriteString(strings.Join(values, " "))
		raw.WriteString("\n")
	}
	return []byte(raw.String())
}
