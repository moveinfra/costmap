package aws

import "net"

var netDNSNotFound = net.DNSError{Err: "no such host", Name: "service.eu-central-1.amazonaws.com", IsNotFound: true}
