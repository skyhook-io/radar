package imagesource

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseProvenanceStatement(t *testing.T) {
	realV1, err := os.ReadFile(filepath.Join("testdata", "radar-provenance-v1.intoto.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	remoteV02, err := os.ReadFile(filepath.Join("testdata", "remote-git-v02.intoto.json"))
	if err != nil {
		t.Fatalf("read remote v0.2 fixture: %v", err)
	}
	remoteV1, err := os.ReadFile(filepath.Join("testdata", "remote-git-v1.intoto.json"))
	if err != nil {
		t.Fatalf("read remote v1 fixture: %v", err)
	}

	const (
		radarDigest = "6a0c6c3e4896d75e65b9668e2cc20e231cec6cb8634d42db3af076ae1c84c1bd"
		sha40       = "fcfc5a7ea5eb4e0aea98f0f8f8724af43e2baf71"
		sha64       = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)

	v02Stmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v0.1",
		"predicateType": "https://slsa.dev/provenance/v0.2",
		"subject": [{"name": "ghcr.io/acme/api", "digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {
			"metadata": {
				"https://mobyproject.org/buildkit@v1#metadata": {
					"vcs": {
						"source": "git@github.com:Acme/API.git",
						"revision": "` + sha40 + `"
					}
				}
			}
		}
	}`)

	dirtyV1Stmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {
			"runDetails": {
				"metadata": {
					"buildkit_metadata": {
						"vcs": {
							"source": "https://user:secret@github.com/acme/api.git?token=1",
							"revision": "` + sha40 + `-dirty"
						}
					}
				}
			}
		}
	}`)

	sha256RepoStmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {
			"runDetails": {
				"metadata": {
					"buildkit_metadata": {
						"vcs": {
							"source": "https://github.com/acme/sha256-repo",
							"revision": "` + strings.ToUpper(sha64) + `"
						}
					}
				}
			}
		}
	}`)

	noVCSStmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {"runDetails": {"metadata": {}}}
	}`)

	configAndDifferingVCSStmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {
			"buildDefinition": {
				"externalParameters": {
					"configSource": {
						"uri": "https://token:secret@github.com/acme/actual.git#main:app",
						"digest": {"sha1": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
					}
				}
			},
			"runDetails": {
				"metadata": {
					"buildkit_metadata": {
						"vcs": {
							"source": "https://github.com/acme/client-hint.git",
							"revision": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-dirty"
						}
					}
				}
			}
		}
	}`)

	httpTarballConfigStmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {
			"buildDefinition": {
				"externalParameters": {
					"configSource": {
						"uri": "https://example.com/builds/context.tar.gz",
						"digest": {"sha256": "` + sha64 + `"}
					}
				}
			}
		}
	}`)

	configSourceStmt := func(uri, digestSHA1 string) []byte {
		return []byte(`{
			"_type": "https://in-toto.io/Statement/v1",
			"predicateType": "https://slsa.dev/provenance/v1",
			"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
			"predicate": {
				"buildDefinition": {
					"externalParameters": {
						"configSource": {
							"uri": "` + uri + `",
							"digest": {"sha1": "` + digestSHA1 + `"}
						}
					}
				}
			}
		}`)
	}

	tarballSHA1WithVCSStmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {
			"buildDefinition": {
				"externalParameters": {
					"configSource": {
						"uri": "https://example.com/builds/context.tar.gz",
						"digest": {"sha1": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
					}
				}
			},
			"runDetails": {
				"metadata": {
					"buildkit_metadata": {
						"vcs": {
							"source": "https://github.com/acme/real-repo.git",
							"revision": "` + sha40 + `"
						}
					}
				}
			}
		}
	}`)

	wrongPredStmt := []byte(`{
		"_type": "https://in-toto.io/Statement/v1",
		"predicateType": "https://spdx.dev/Document",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {}
	}`)

	wrongTypeStmt := []byte(`{
		"_type": "https://example.com/unknown",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
		"predicate": {}
	}`)

	oversized := bytes.Repeat([]byte(" "), MaxProvenanceBytes+1)

	tests := []struct {
		name          string
		statement     []byte
		subjectDigest string
		want          *Provenance
		wantErr       error
		anyErr        bool
	}{
		{
			name:          "real radar v1 fixture with sha256 prefix",
			statement:     realV1,
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/skyhook-io/radar",
				Revision: sha40,
			},
		},
		{
			name:          "real radar v1 fixture with bare uppercase digest",
			statement:     realV1,
			subjectDigest: strings.ToUpper(radarDigest),
			want: &Provenance{
				Source:   "https://github.com/skyhook-io/radar",
				Revision: sha40,
			},
		},
		{
			name:          "real radar v1 fixture with empty subjectDigest skips check",
			statement:     realV1,
			subjectDigest: "",
			want: &Provenance{
				Source:   "https://github.com/skyhook-io/radar",
				Revision: sha40,
			},
		},
		{
			name:          "slsa v0.2 with in-toto v0.1 statement",
			statement:     v02Stmt,
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/Acme/API",
				Revision: sha40,
			},
		},
		{
			name:          "dirty revision stripped and flagged, userinfo stripped from source",
			statement:     dirtyV1Stmt,
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/api",
				Revision: sha40,
				Dirty:    true,
			},
		},
		{
			name:          "64-hex sha256 repository commit accepted",
			statement:     sha256RepoStmt,
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/sha256-repo",
				Revision: sha64,
			},
		},
		{
			name:          "valid provenance without vcs metadata returns nil, nil",
			statement:     noVCSStmt,
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "remote git build slsa v0.2 configSource without vcs extension",
			statement:     remoteV02,
			subjectDigest: "sha256:1111111111111111111111111111111111111111111111111111111111111111",
			want: &Provenance{
				Source:   "https://github.com/acme/remote-app",
				Revision: "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2",
			},
		},
		{
			name:          "remote git build slsa v1 configSource with SCP URI and subdir fragment",
			statement:     remoteV1,
			subjectDigest: "sha256:2222222222222222222222222222222222222222222222222222222222222222",
			want: &Provenance{
				Source:   "https://github.com/acme/remote-app",
				Revision: "b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3",
			},
		},
		{
			name:          "configSource preferred over differing client vcs hint (hint retained)",
			statement:     configAndDifferingVCSStmt,
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:       "https://github.com/acme/actual",
				Revision:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				HintSource:   "https://github.com/acme/client-hint",
				HintRevision: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				HintDirty:    true,
			},
		},
		{
			name:          "non-git HTTP tarball configSource ignored",
			statement:     httpTarballConfigStmt,
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "non-git HTTP tarball configSource with sha1 digest ignored",
			statement:     configSourceStmt("https://example.com/builds/context.tar.gz", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "tarball configSource sha1 digest does not override vcs metadata",
			statement:     tarballSHA1WithVCSStmt,
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/real-repo",
				Revision: sha40,
			},
		},
		{
			name:          "plain http URL without .git or #ref ignores sha1 digest",
			statement:     configSourceStmt("https://github.com/acme/app", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "empty configSource uri ignores sha1 digest",
			statement:     configSourceStmt("", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "http URL with empty fragment ignores sha1 digest",
			statement:     configSourceStmt("https://example.com/builds/context.tar.gz#", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "non-git scheme ignores sha1 digest",
			statement:     configSourceStmt("s3://bucket/context.tar.gz", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "ftp scheme with .git ignores sha1 digest",
			statement:     configSourceStmt("ftp://example.com/acme/app.git", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want:          nil,
		},
		{
			name:          "https BuildKit git context with #ref fragment accepts sha1 digest",
			statement:     configSourceStmt("https://github.com/acme/app#main", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/app",
				Revision: sha40,
			},
		},
		{
			name:          "http BuildKit git context with #ref:subdir fragment accepts sha1 digest",
			statement:     configSourceStmt("http://git.internal:8080/acme/app#refs/heads/main:services/api", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "http://git.internal:8080/acme/app",
				Revision: sha40,
			},
		},
		{
			name:          "https URL ending in .git without fragment accepts sha1 digest",
			statement:     configSourceStmt("https://github.com/acme/app.git", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/app",
				Revision: sha40,
			},
		},
		{
			name:          "git:// URI accepts sha1 digest",
			statement:     configSourceStmt("git://git.internal/acme/app", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "git://git.internal/acme/app",
				Revision: sha40,
			},
		},
		{
			name:          "ssh:// URI accepts sha1 digest",
			statement:     configSourceStmt("ssh://git@github.com/acme/app", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/app",
				Revision: sha40,
			},
		},
		{
			name:          "SCP git@host: URI without .git accepts sha1 digest",
			statement:     configSourceStmt("git@github.com:acme/app", sha40),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/app",
				Revision: sha40,
			},
		},
		{
			name:          "subject digest mismatch",
			statement:     realV1,
			subjectDigest: "sha256:0000000000000000000000000000000000000000000000000000000000000000",
			wantErr:       ErrSubjectDigestMismatch,
		},
		{
			name:          "empty hash after sha256 prefix mismatches",
			statement:     realV1,
			subjectDigest: "sha256:",
			wantErr:       ErrSubjectDigestMismatch,
		},
		{
			name:          "wrong predicate type",
			statement:     wrongPredStmt,
			subjectDigest: "sha256:" + radarDigest,
			wantErr:       ErrUnsupportedPredicateType,
		},
		{
			name:          "wrong statement type",
			statement:     wrongTypeStmt,
			subjectDigest: "sha256:" + radarDigest,
			wantErr:       ErrUnsupportedStatementType,
		},
		{
			name:          "over 1 MiB rejected",
			statement:     oversized,
			subjectDigest: "sha256:" + radarDigest,
			wantErr:       ErrStatementTooLarge,
		},
		{
			name:      "malformed JSON rejected",
			statement: []byte("{not json"),
			anyErr:    true,
		},
		{
			name:      "nil input rejected without panic",
			statement: nil,
			anyErr:    true,
		},
		{
			name:      "gzipped bytes rejected without panic",
			statement: []byte{0x1f, 0x8b, 0x08, 0x00},
			anyErr:    true,
		},
		{
			name: "configSource repo without digest keeps disagreeing vcs revision as hint only",
			statement: []byte(`{
				"_type": "https://in-toto.io/Statement/v1",
				"predicateType": "https://slsa.dev/provenance/v1",
				"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
				"predicate": {
					"buildDefinition": {
						"externalParameters": {
							"configSource": {
								"uri": "https://github.com/acme/actual.git#main"
							}
						}
					},
					"runDetails": {
						"metadata": {
							"buildkit_metadata": {
								"vcs": {
									"source": "https://github.com/acme/other.git",
									"revision": "` + sha40 + `-dirty"
								}
							}
						}
					}
				}
			}`),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:       "https://github.com/acme/actual",
				HintSource:   "https://github.com/acme/other",
				HintRevision: sha40,
				HintDirty:    true,
			},
		},
		{
			name: "configSource repo without digest promotes vcs revision when repos match",
			statement: []byte(`{
				"_type": "https://in-toto.io/Statement/v1",
				"predicateType": "https://slsa.dev/provenance/v1",
				"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
				"predicate": {
					"buildDefinition": {
						"externalParameters": {
							"configSource": {
								"uri": "https://github.com/acme/actual.git#main"
							}
						}
					},
					"runDetails": {
						"metadata": {
							"buildkit_metadata": {
								"vcs": {
									"source": "https://github.com/Acme/Actual.git",
									"revision": "` + sha40 + `"
								}
							}
						}
					}
				}
			}`),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/actual",
				Revision: sha40,
			},
		},
		{
			name: "git+https configSource URI with digest.gitCommit accepted",
			statement: []byte(`{
				"_type": "https://in-toto.io/Statement/v1",
				"predicateType": "https://slsa.dev/provenance/v1",
				"subject": [{"digest": {"sha256": "` + radarDigest + `"}}],
				"predicate": {
					"buildDefinition": {
						"externalParameters": {
							"configSource": {
								"uri": "git+https://github.com/acme/app",
								"digest": {"gitCommit": "` + sha40 + `"}
							}
						}
					}
				}
			}`),
			subjectDigest: "sha256:" + radarDigest,
			want: &Provenance{
				Source:   "https://github.com/acme/app",
				Revision: sha40,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseProvenanceStatement(tc.statement, tc.subjectDigest)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				if got != nil {
					t.Fatalf("got %#v on error, want nil", got)
				}
				return
			}
			if tc.anyErr {
				if err == nil {
					t.Fatalf("expected error, got nil (result %#v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}
