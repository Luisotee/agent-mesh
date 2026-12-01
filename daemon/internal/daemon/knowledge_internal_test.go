package daemon

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func TestAManagedBlockIsReplacedAppendedAndRemovedLeavingTheRestAlone(t *testing.T) {
	t.Parallel()
	block := privateBegin + "\n- /a\n" + privateEnd + "\n"
	user := "# mine\n\nsome rule\n"
	with := setBlock(user, privateBegin, privateEnd, block)
	if !strings.HasPrefix(with, user) || !strings.HasSuffix(with, block) {
		t.Fatalf("appended block: %q", with)
	}
	again := setBlock(with, privateBegin, privateEnd, block)
	if again != with {
		t.Errorf("a second sync changed the file:\n%q\n%q", with, again)
	}
	other := privateBegin + "\n- /b\n" + privateEnd + "\n"
	if got := setBlock(with, privateBegin, privateEnd, other); !strings.Contains(got, "- /b") || strings.Contains(got, "- /a") || !strings.HasPrefix(got, user) {
		t.Errorf("replaced block: %q", got)
	}
	if got := setBlock(with, privateBegin, privateEnd, ""); got != "# mine\n\nsome rule\n" {
		t.Errorf("removed block left %q", got)
	}
	if got := setBlock(block, privateBegin, privateEnd, ""); got != "" {
		t.Errorf("a file of only the block should end empty, got %q", got)
	}
	if got := setBlock("", privateBegin, privateEnd, ""); got != "" {
		t.Errorf("nothing to remove: %q", got)
	}
}

func TestAnEntrysKindsDefaultToTheUsersThree(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestTheFreeRefusalNamesTheListingOrTheKnowledge(t *testing.T) {
	t.Parallel()
	if got := freeCause("shop-api", "/x/shop-api"); !strings.Contains(got, "repos.no_free_models") {
		t.Errorf("listing: %q", got)
	}
	if got := freeCause("shop-api", privateHolderListed); !strings.Contains(got, "knowledge") || strings.Contains(got, "repos.no_free_models") {
		t.Errorf("private: %q", got)
	}
}

func TestTheFreeRefusalOfAnAgentWithNoRepoReadsAsASentence(t *testing.T) {
	t.Parallel()
	if got := freeCause("", privateHolderListed); !strings.HasPrefix(got, "this agent was told") {
		t.Errorf("%q", got)
	}
}

func TestAPrivateFilesChangeEventLosesItsValuesForAnAgentAndOtherEventsPass(t *testing.T) {
	t.Parallel()
	v := structpb.NewStringValue("/srv/servers.md")
	ev := &v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{Key: "private.files", Value: v, Previous: v}}}
	got := redactPrivateEvent(ev).GetSettingChanged()
	if got.Key != "private.files" || got.Value != nil || got.Previous != nil {
		t.Errorf("redacted: %v", got)
	}
	if ev.GetSettingChanged().Value == nil {
		t.Error("the original event was changed: the user's stream shares it")
	}
	other := &v1.Event{Payload: &v1.Event_SettingChanged{SettingChanged: &v1.SettingChanged{Key: "quota_stop", Value: v}}}
	if redactPrivateEvent(other) != other {
		t.Error("another setting's event was copied or changed")
	}
}

func TestABlockWithoutItsEndMarkerIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	text := "# mine\n\n" + privateBegin + "\n- /old\n\nmy own line after the cut end\n"
	block := privateBegin + "\n- /new\n" + privateEnd + "\n"
	if got := setBlock(text, privateBegin, privateEnd, block); got != text {
		t.Errorf("an unterminated block was rewritten:\n%q", got)
	}
	if got := setBlock(text, privateBegin, privateEnd, ""); got != text {
		t.Errorf("an unterminated block was cut:\n%q", got)
	}
}

// A one-line field of the store is written into a code span or a heading of the text an agent reads: a backtick, a
// line break or a control character would break out of it.
func TestCheckLineRefusesWhatWouldBreakOutOfAMarkdownLine(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"a`b", "a\nb", "a\rb", "a\x00b", strings.Repeat("x", 256)} {
		if err := checkLine("address", v, 255); err == nil {
			t.Errorf("%q passed", v)
		}
	}
	for _, v := range []string{"", "10.0.0.7", "web.example.com", "the box in the closet (ARM)"} {
		if err := checkLine("address", v, 255); err != nil {
			t.Errorf("%q refused: %v", v, err)
		}
	}
}
