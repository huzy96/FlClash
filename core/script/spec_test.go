package script

import (
	"testing"
	"time"
)

func TestParseLineHTTPRequest(t *testing.T) {
	spec, err := ParseLine("rewrite = type=http-request,pattern=^https://example\\.com/api,script-path=rewrite.js,requires-body=true,timeout=5,max-size=65536")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name != "rewrite" || spec.Type != TypeHTTPRequest {
		t.Fatalf("name/type = %q/%q", spec.Name, spec.Type)
	}
	if spec.Pattern != `^https://example\.com/api` {
		t.Fatalf("pattern = %q", spec.Pattern)
	}
	if spec.Path != "rewrite.js" {
		t.Fatalf("path = %q", spec.Path)
	}
	if !spec.RequiresBody {
		t.Fatal("requires-body not parsed")
	}
	if spec.Timeout != 5*time.Second {
		t.Fatalf("timeout = %s", spec.Timeout)
	}
	if spec.MaxSize != 65536 {
		t.Fatalf("max-size = %d", spec.MaxSize)
	}
}

func TestParseLineBacktickQuotedValues(t *testing.T) {
	spec, err := ParseLine("cronjob = type=cron,cronexp=`0 9 * * *`,script-path=`my script, v2.js`,argument=`a=b,c`")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Cronexp != "0 9 * * *" {
		t.Fatalf("cronexp = %q", spec.Cronexp)
	}
	if spec.Path != "my script, v2.js" {
		t.Fatalf("path = %q", spec.Path)
	}
	if spec.Argument != "a=b,c" {
		t.Fatalf("argument = %q", spec.Argument)
	}
}

func TestParseLineEventAndGeneric(t *testing.T) {
	event, err := ParseLine("net = type=event,event-name=network-changed,script-path=net.js")
	if err != nil {
		t.Fatal(err)
	}
	if event.Type != TypeEvent || event.Event != "network-changed" {
		t.Fatalf("event spec = %+v", event)
	}
	generic, err := ParseLine("tool = type=generic,script-path=tool.js")
	if err != nil {
		t.Fatal(err)
	}
	if generic.Type != TypeGeneric {
		t.Fatalf("generic spec = %+v", generic)
	}
}

func TestParseLineIgnoresUnsupportedParams(t *testing.T) {
	spec, err := ParseLine("r = type=http-response,pattern=x,script-path=r.js,debug=true,engine=webkit,img-url=a.png,policy=direct")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Type != TypeHTTPResponse {
		t.Fatalf("type = %q", spec.Type)
	}
}

func TestParseLineRejectsBadInput(t *testing.T) {
	cases := []string{
		"",
		"no-params",
		" = type=cron,cronexp=* * * * *,script-path=a.js",
		"x = type=http-request,script-path=a.js",
		"x = type=cron,script-path=a.js",
		"x = type=event,script-path=a.js",
		"x = type=unknown,script-path=a.js",
		"x = type=generic",
		"x = type=generic,script-path=a.js,timeout=-1",
		"x = type=generic,script-path=a.js,max-size=0",
		"x = type=generic,script-path=a.js,argument=`open",
	}
	for _, line := range cases {
		if _, err := ParseLine(line); err == nil {
			t.Fatalf("ParseLine(%q) succeeded, want error", line)
		}
	}
}
