package daemon

import (
	"strings"
	"testing"
)

func TestThePrivateBlockIsReplacedAppendedAndRemovedLeavingTheRestAlone(t *testing.T) {
	block := privateBegin + "\n- /a\n" + privateEnd + "\n"
	user := "# mine\n\nsome rule\n"
	with := setPrivateBlock(user, block)
	if !strings.HasPrefix(with, user) || !strings.HasSuffix(with, block) {
		t.Fatalf("appended block: %q", with)
	}
	again := setPrivateBlock(with, block)
	if again != with {
		t.Errorf("a second sync changed the file:\n%q\n%q", with, again)
	}
	other := privateBegin + "\n- /b\n" + privateEnd + "\n"
	if got := setPrivateBlock(with, other); !strings.Contains(got, "- /b") || strings.Contains(got, "- /a") || !strings.HasPrefix(got, user) {
		t.Errorf("replaced block: %q", got)
	}
	if got := setPrivateBlock(with, ""); got != "# mine\n\nsome rule\n" {
		t.Errorf("removed block left %q", got)
	}
	if got := setPrivateBlock(block, ""); got != "" {
		t.Errorf("a file of only the block should end empty, got %q", got)
	}
	if got := setPrivateBlock("", ""); got != "" {
		t.Errorf("nothing to remove: %q", got)
	}
}

func TestAnEntrysKindsDefaultToTheUsersThree(t *testing.T) {
	def := privateFile{Path: "/x"}
	for kind, want := range map[string]bool{"claude": true, "agy": true, "opencode": true, "copilot": false} {
		if got := def.allows(kind); got != want {
			t.Errorf("default allows(%s) = %v, want %v", kind, got, want)
		}
	}
	named := privateFile{Path: "/x", Kinds: []string{"copilot"}}
	if !named.allows("copilot") || named.allows("claude") {
		t.Error("named kinds are exactly those named")
	}
}

func TestACopyOfTheRulesForAnAgentThatMayNotSeeThemLosesEveryLineNamingAPrivateFile(t *testing.T) {
	d := &Daemon{}
	files := []privateFile{{Path: "~/projects/CLAUDE.md"}, {Path: "/srv/keys.md"}}
	text := "rule one\n- servers: ~/projects/CLAUDE.md\nrule two\nsee /srv/keys.md now\n" + privateBegin + "\n- /srv/keys.md\n" + privateEnd + "\n"
	if got := d.withoutPrivate(text, files, false); got != "rule one\nrule two\n" {
		t.Errorf("not allowed: %q", got)
	}
	// An agent that may see them is told through its doorbell: the block still goes, the user's own lines stay.
	if got := d.withoutPrivate(text, files, true); strings.Contains(got, privateBegin) || !strings.Contains(got, "~/projects/CLAUDE.md") {
		t.Errorf("allowed: %q", got)
	}
}

func TestTheFreeRefusalNamesTheListingOrThePrivateFiles(t *testing.T) {
	if got := freeCause("shop-api", "/x/shop-api"); !strings.Contains(got, "repos.no_free_models") {
		t.Errorf("listing: %q", got)
	}
	if got := freeCause("shop-api", privateHolderListed); !strings.Contains(got, "private.files") || strings.Contains(got, "repos.no_free_models") {
		t.Errorf("private: %q", got)
	}
}
