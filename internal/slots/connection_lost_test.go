package slots

import "testing"

// A reset whose connection to MySQL or Redis was lost, or could not be made,
// fails for a reason that a second run after the restart may not meet; the
// drivers' own words say so. Another failure that only mentions a
// connection (a syntax error, a missing method, an HTTPS or HTTP client's
// failure) is none.
func TestConnectionLostMatchesTheDriversWords(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"ActiveRecord::ConnectionFailed: Trilogy::SSLError: trilogy_query_recv: SSL Error: unexpected eof while reading": true,
		"Trilogy::SSLError: trilogy_query_recv: SSL Error: unexpected eof while reading":                                 true,
		"Trilogy::EOFError: trilogy_query_recv: TRILOGY_CLOSED_CONNECTION":                                               true,
		"ActiveRecord::ConnectionFailed: Trilogy::Error: trilogy_ping":                                                   true,
		"Mysql2::Error::ConnectionError: Lost connection to MySQL server during query":                                   true,
		"ERROR 2013 (HY000): Lost connection to server during query":                                                     true,
		"Mysql2::Error: Can't connect to MySQL server on '127.0.0.1:3306' (61)":                                          true,
		"ERROR 2002 (HY000): Can't connect to local MySQL server through socket '/tmp/mysql.sock' (2)":                   true,
		"ERROR 2002 (HY000): Can't connect to server on '127.0.0.1' (36)":                                                true,
		"Redis::CannotConnectError: Waited 1 seconds":                                                                    true,
		"RedisClient::CannotConnectError: Connection refused - connect(2) for 127.0.0.1:6379":                            true,

		`ActiveRecord::ConnectionNotEstablished: Connection refused - Connection refused - connect(2) for "127.0.0.1" port 1`: true,

		fkRefusal: false,
		"ActiveRecord::ConnectionNotEstablished: No connection pool for 'ApplicationRecord' found.":                                 false,
		"Errno::ECONNREFUSED: Failed to open TCP connection to 127.0.0.1:9200 (Connection refused - connect(2) for 127.0.0.1:9200)": false,
		"Trilogy::ProtocolError: 1064: You have an error in your SQL syntax; check the manual that corresponds to your MySQL server version " +
			"for the right syntax to use near 'connection varchar(255)' at line 4": false,
		"NoMethodError: undefined method 'connection' for nil":                                        false,
		"ActiveRecord::NoDatabaseError: Unknown database 'talkable_development__review1'":             false,
		"OpenSSL::SSL::SSLError: SSL_connect returned=1 errno=0 state=error: certificate has expired": false,
		"Faraday::ConnectionFailed: Failed to open TCP connection to example.com:443":                 false,
		"EOFError: end of file reached":                                                               false,
		"exit 1":                                                                                      false,
		"":                                                                                            false,
	} {
		if got := ConnectionLost(text); got != want {
			t.Errorf("ConnectionLost(%q) = %v, want %v", text, got, want)
		}
	}
}
