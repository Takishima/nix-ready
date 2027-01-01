package trust

import (
	"strings"
	"testing"
)

const (
	textLeaf = "cqx51r84k59f5xa7mkl9yiphvvpfhmwp-text-leaf"
	// The NAR of the path named dependent, under two names that its content address gives.
	dependentNar     = "sha256:1dw8xl72vc6r02i93am2jc59y240njk68gx4jg865mr5l2l8cbrk"
	addressed        = "wkqx1x96nsbxmymj4pxmfcybw0wgx4f0-crafted"
	addressedWithRef = "References: " + dependency + "\nCA: fixed:r:" + dependentNar + "\n"
)

func info(baseName, lines string) string {
	return "StorePath: /nix/store/" + baseName + "\n" +
		"URL: nar/file.nar\n" +
		"NarHash: " + dependentNar + "\n" +
		"NarSize: 168\n" +
		lines
}

// Each path is one that Nix 2.35.4 made for the content, or took from a cache without a signature.
func TestAPathThatItsContentAddressGivesNeedsNoSignature(t *testing.T) {
	tests := []struct {
		name, baseName, lines string
	}{
		{"a NAR", "xmjpa5r2h3pxm93ii60bvl0ija63ywxc-src.txt", "CA: fixed:r:sha256:01qc98smd9vsjgcjnh4np64y4wc19hcrn0bfbkll5m41hs2xp4h1\n"},
		{"a NAR with a reference", addressed, addressedWithRef},
		{
			"a NAR that references itself", "qhkvz9zaixwiq4j6f3npkmf8ss5jhccy-crafted",
			"References: " + dependency + " qhkvz9zaixwiq4j6f3npkmf8ss5jhccy-crafted\nCA: fixed:r:sha256:07qy3lf1n6hr30bic58l2c91240g1q6hq2qa1440f1h50h1h4080\n",
		},
		{"a NAR under sha1", "xrjli6ch0byj0dnigrv82ndcwl75lfs2-dir", "CA: fixed:r:sha1:nw0ifvmdnldnrwsm0kisq6dmh6gq2d9a\n"},
		{"a file", "l9j1ajfhs3dic8xpfb89si8qilswkvv7-src.txt", "CA: fixed:sha256:1i4bw9ch3gkc5r4cps8iwvzz2iq1lkcyx3nzq688fzszpzp591jw\n"},
		{"a file from cache.nixos.org", "wj7phsmi7ncidl8k00p489krqss7n9sd-hello-2.12.3.tar.gz", "CA: fixed:sha256:183a6rxnhixiyykd7qis0y9g9cfqhpkk872a245y3zl28can0pqd\n"},
		{
			"a file under sha512", "4165i3dzlfzlxfszvd1wi30lpm5lqhcn-src.txt",
			"CA: fixed:sha512:26iz1zjhpykclsvp01f3jq1jc1al55bl90np3hh59ih8i118as7zr1qvm5bc40s5cl0d2m0b71nf8gsc5c06g0bgqa7xk4cq78j4zys\n",
		},
		{"a text", textLeaf, "CA: text:sha256:02s4b20l4ii8l4hjc5y998p9y5b0kzbq1dkdvsk4jgj38cgid4cz\n"},
		{
			"a text with a reference", "f2hqnszl5yxbfraxfnii4a6nxc6dn556-text-ref",
			"References: " + textLeaf + "\nCA: text:sha256:10jyff3vx230vs1zhx5kyz53c2wk2m3y15dvx2954nancs20w721\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			accepted, err := Policy{}.Accepts(nixStore, parse(t, nixStore, info(test.baseName, test.lines)), false)
			if !accepted || err != nil {
				t.Errorf("Accepts = %t, %v, want true", accepted, err)
			}
		})
	}
}

func TestAContentAddressCountsInTheStoreItWasMadeFor(t *testing.T) {
	inAnotherStore := strings.Replace(info(addressed, addressedWithRef), "/nix/store/", "/gnu/store/", 1)
	accepted, err := Policy{}.Accepts("/gnu/store", parse(t, "/gnu/store", inAnotherStore), false)
	if accepted || err != nil {
		t.Errorf("Accepts = %t, %v, want false", accepted, err)
	}
}

func TestAContentAddressThatGivesAnotherPath(t *testing.T) {
	const (
		withoutReference = "CA: fixed:r:" + dependentNar + "\n"
		problem          = "the content address gives another store path"
	)
	withReference := "References: " + textLeaf + "\n" + withoutReference
	signed := Policy{Keys: trusting(ownPublicKey("own-1"))}
	tests := []struct {
		name         string
		lines        string
		policy       Policy
		trustedCache bool
		wantErr      bool
		stopsNix     bool
	}{
		{name: "without a signature", lines: withoutReference, policy: signed},
		{name: "with a changed reference", lines: withReference, policy: signed},
		{name: "signed, with a reference", lines: withReference + sign(t, "own-1", info(dependent, withReference)), policy: signed, wantErr: true},
		{name: "signed, without a reference", lines: withoutReference + sign(t, "own-1", info(dependent, withoutReference)), policy: signed, wantErr: true, stopsNix: true},
		{name: "no signature required, with a reference", lines: withReference, policy: Policy{AcceptUnsigned: true}, wantErr: true},
		{name: "no signature required, without a reference", lines: withoutReference, policy: Policy{AcceptUnsigned: true}, wantErr: true, stopsNix: true},
		{name: "from a trusted cache, with a reference", lines: withReference, policy: signed, trustedCache: true, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			accepted, err := test.policy.Accepts(nixStore, parse(t, nixStore, info(dependent, test.lines)), test.trustedCache)
			switch {
			case accepted:
				t.Error("Accepts = true, want false")
			case !test.wantErr && err != nil:
				t.Errorf("error = %v, want none", err)
			case test.wantErr && (err == nil || err.Error() != problem || StopsNix(err) != test.stopsNix):
				t.Errorf("error = %v, which stops Nix: %t, want %q, which stops Nix: %t", err, StopsNix(err), problem, test.stopsNix)
			}
		})
	}
}

func TestAContentAddressThatNixFailsOn(t *testing.T) {
	tests := []struct {
		name, baseName, lines, want string
	}{
		{
			"a text that references itself", textLeaf,
			"References: " + textLeaf + "\nCA: text:sha256:02s4b20l4ii8l4hjc5y998p9y5b0kzbq1dkdvsk4jgj38cgid4cz\n",
			"the content address is of a text, and the path references itself",
		},
		{
			"a text under sha1", textLeaf, "CA: text:sha1:nw0ifvmdnldnrwsm0kisq6dmh6gq2d9a\n",
			"the content address is of a text, and its hash is sha1, not sha256",
		},
		{
			"a file with a reference", dependent, "References: " + dependency + "\nCA: fixed:" + dependentNar + "\n",
			"the content address is of a kind that allows no reference, and the path has one",
		},
		{
			"a file that references itself", dependent, "References: " + dependent + "\nCA: fixed:" + dependentNar + "\n",
			"the content address is of a kind that allows no reference, and the path has one",
		},
		{
			"a NAR under sha1 with a reference", dependent, "References: " + dependency + "\nCA: fixed:r:sha1:nw0ifvmdnldnrwsm0kisq6dmh6gq2d9a\n",
			"the content address is of a kind that allows no reference, and the path has one",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed := parse(t, nixStore, info(test.baseName, test.lines))
			accepted, err := Policy{}.Accepts(nixStore, parsed, false)
			if accepted || err == nil || err.Error() != test.want || !StopsNix(err) {
				t.Errorf("Accepts = %t, %v, want the error %q, which stops Nix", accepted, err, test.want)
			}
			// Nix fetches a path with a reference before it reads such a content address, and then asks the next cache.
			stops := len(parsed.References) == 0
			for _, trustedCache := range []bool{false, true} {
				accepted, err := Policy{AcceptUnsigned: !trustedCache}.Accepts(nixStore, parsed, trustedCache)
				if accepted || err == nil || err.Error() != test.want || StopsNix(err) != stops {
					t.Errorf("where no path needs a signature: Accepts = %t, %v, want the error %q, and StopsNix = %t", accepted, err, test.want, stops)
				}
			}
		})
	}
}
