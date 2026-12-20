package maven

import "testing"

func TestIsMutable(t *testing.T) {
	t.Parallel()

	for p, want := range map[string]bool{
		"org/acme/lib/maven-metadata.xml":                                                    true,
		"org/acme/lib/maven-metadata.xml.sha1":                                               true,
		"archetype-catalog.xml":                                                              true,
		"org/acme/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar":                                     true,
		"org/acme/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar.sha1":                                true,
		"org/acme/lib/1.1-SNAPSHOT/lib-1.1-20261220.101010-1.jar":                            false,
		"org/acme/lib/1.1-SNAPSHOT/lib-1.1-20261220.101010-1.jar.sha1":                       false,
		"org/acme/lib/1.0/lib-1.0.jar":                                                       false,
		"com.acme/lib_2.13/1.0-SNAPSHOT/jars/lib_2.13.jar":                                   true,
		"com.acme/lib_2.13/1.0-SNAPSHOT/ivys/ivy.xml":                                        true,
		"com.acme/lib_2.13/1.0/ivys/ivy.xml":                                                 false,
		"org/acme/lib-SNAPSHOT/1.0/lib-SNAPSHOT-1.0.jar":                                     false,
		"org/acme/lib-SNAPSHOT/maven-metadata.xml":                                           true,
		"org/acme/lib/1.1-20261220.101010-1-SNAPSHOT/lib-1.1-20261220.101010-1-SNAPSHOT.jar": true,
		"org/acme/lib-SNAPSHOT/1.1-SNAPSHOT/lib-SNAPSHOT-1.1-20261220.101010-1.jar":          false,
		"org/acme/lib/1.1-SNAPSHOT/lib-1.1-20261220.101010-1-sources.jar.asc":                false,
		"lib-1.1-SNAPSHOT.jar":                                                               false,
	} {
		if got := IsMutable(p); got != want {
			t.Errorf("IsMutable(%q) = %t, want %t", p, got, want)
		}
	}
}
