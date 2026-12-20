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
		"lib-1.1-SNAPSHOT.jar":                                                               true,
		"com.acme/lib/1.0-SNAPSHOT/test-jars/lib.jar":                                        true,
		"com.acme/lib/1.0-SNAPSHOT/maven-plugins/lib.jar":                                    true,
		"com.acme/lib/jars/lib-1.0-SNAPSHOT.jar":                                             true,
		"com.acme/lib/jars/lib-1.0-SNAPSHOT-sources.jar":                                     true,
		"com.acme/lib/jars/lib-1.0.jar":                                                      false,
		"com.acme/lib/ivys/ivy-1.0-SNAPSHOT.xml":                                             true,
		"com.acme/jars/lib-1.0-SNAPSHOT.jar":                                                 true,
		"org/acme/lib/SNAPSHOT/lib-SNAPSHOT.jar":                                             true,
		"org/acme/lib/SNAPSHOT/lib-20261220.101010-1.jar":                                    false,
		"org/acme/lib-1.1/1.1-SNAPSHOT/lib-1.1-1.1-20261220.101010-1.jar":                    false,
		"org/acme/log4j-1.2-api/1-SNAPSHOT/log4j-1.2-api-1-20261220.101010-1.jar":            false,
		"com.acme/javadoc.jars/lib-1.0-SNAPSHOT-javadoc.jar":                                 true,
		"com.acme/lib/1.0-SNAPSHOT/jar/lib.jar":                                              true,
		"com.acme/lib/jar/lib-1.0-SNAPSHOT.jar":                                              true,
		"org/acme/lib/1.0.SNAPSHOT/lib-1.0.SNAPSHOT.jar":                                     true,
		"org/acme/lib/1.0.SNAPSHOT/lib-1.0.20261220.101010-1.jar":                            false,
		"org/acme/lib/\xff-SNAPSHOT/lib.jar":                                                 true,
	} {
		if got := IsMutable(p); got != want {
			t.Errorf("IsMutable(%q) = %t, want %t", p, got, want)
		}
	}
}
