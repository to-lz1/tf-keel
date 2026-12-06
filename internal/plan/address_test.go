package plan

import "testing"

func TestModuleKey(t *testing.T) {
	for _, tc := range []struct {
		addr, want string
		wantErr    bool
	}{
		{"", "", false},
		{"module.a", "a", false},
		{"module.a[0].module.b", "a.b", false},
		{`module.a["x.y"].module.b["q\"]"]`, "a.b", false},
		{`module.a["k"]`, "a", false},
		{"module.", "", true},
		{"module.a[]", "", true},
		{`module.a["x"`, "", true},
		{"aws_vpc.main", "", true},
		{"module.a.aws_vpc", "", true},
	} {
		got, err := ModuleKey(tc.addr)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("ModuleKey(%q) = %q, %v; want %q, err=%v", tc.addr, got, err, tc.want, tc.wantErr)
		}
	}
}
