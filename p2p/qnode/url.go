// Copyright 2018 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package qnode

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"

	"github.com/theQRL/go-qrl/p2p/qnr"
)

var (
	incompleteNodeURL = regexp.MustCompile("(?i)^(?:qnode://)?([0-9a-f]+)$")
	lookupIPFunc      = net.LookupIP
)

// MustParseURL parses a node URL. It panics if the URL is not valid.
func MustParseURL(rawurl string) *Node {
	n, err := ParseURL(rawurl)
	if err != nil {
		panic("invalid node URL: " + err.Error())
	}
	return n
}

// ParseURL parses a node URL.
//
// A node URL names a node by its ID, which is the hash of the node's public key. The
// URL does not carry the key itself: whoever connects to the node receives the key from
// it and checks that it hashes to the ID.
//
// There are two basic forms of node URLs:
//
//   - incomplete nodes, which only have the node ID
//   - complete nodes, which contain the node ID and IP/Port information
//
// For incomplete nodes, the designator must look like one of these
//
//	qnode://<hex node id>
//	<hex node id>
//
// For complete nodes, the node ID is encoded in the username portion
// of the URL, separated from the host by an @ sign. The hostname can
// only be given as an IP address or using DNS domain name.
// The port in the host name section is the TCP listening port. If the
// TCP and UDP (discovery) ports differ, the UDP port is specified as
// query parameter "discport".
//
// In the following example, the node URL describes
// a node with IP address 10.3.58.6, TCP listening port 30303
// and UDP discovery port 30301.
//
//	qnode://<hex node id>@10.3.58.6:30303?discport=30301
func ParseURL(rawurl string) (*Node, error) {
	if m := incompleteNodeURL.FindStringSubmatch(rawurl); m != nil {
		id, err := ParseID(m[1])
		if err != nil {
			return nil, fmt.Errorf("invalid node ID (%v)", err)
		}
		return NewUnsigned(id, nil, 0, 0), nil
	}
	return parseComplete(rawurl)
}

// NewUnsigned creates a node from its ID and endpoint information, as given in a node
// URL or learned from another node. The record contained in the node has no identity
// scheme, no key and a zero-length signature: nothing in it is vouched for by the node
// it names. Connecting to the node is what establishes that the node behind the
// endpoint holds the key the ID was derived from.
func NewUnsigned(id ID, ip net.IP, tcp, udp int) *Node {
	var r qnr.Record
	if len(ip) > 0 {
		r.Set(qnr.IP(ip))
	}
	if udp != 0 {
		r.Set(qnr.UDP(udp))
	}
	if tcp != 0 {
		r.Set(qnr.TCP(tcp))
	}
	if err := r.SetSig(unsignedID{}, []byte{}); err != nil {
		panic(err)
	}
	return &Node{r: r, id: id}
}

// isUnsigned returns true for nodes created by NewUnsigned.
func isUnsigned(n *Node) bool {
	return n.r.IdentityScheme() == "" && len(n.r.Signature()) == 0
}

func parseComplete(rawurl string) (*Node, error) {
	var (
		id               ID
		tcpPort, udpPort uint64
	)
	u, err := url.Parse(rawurl)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "qnode" {
		return nil, errors.New("invalid URL scheme, want \"qnode\"")
	}
	// Parse the Node ID from the user portion.
	if u.User == nil {
		return nil, errors.New("does not contain node ID")
	}
	if id, err = ParseID(u.User.String()); err != nil {
		return nil, fmt.Errorf("invalid node ID (%v)", err)
	}
	// Parse the IP address.
	ip := net.ParseIP(u.Hostname())
	if ip == nil {
		ips, err := lookupIPFunc(u.Hostname())
		if err != nil {
			return nil, err
		}
		ip = ips[0]
	}
	// Ensure the IP is 4 bytes long for IPv4 addresses.
	if ipv4 := ip.To4(); ipv4 != nil {
		ip = ipv4
	}
	// Parse the port numbers.
	if tcpPort, err = strconv.ParseUint(u.Port(), 10, 16); err != nil {
		return nil, errors.New("invalid port")
	}
	udpPort = tcpPort
	qv := u.Query()
	if qv.Get("discport") != "" {
		udpPort, err = strconv.ParseUint(qv.Get("discport"), 10, 16)
		if err != nil {
			return nil, errors.New("invalid discport in query")
		}
	}
	return NewUnsigned(id, ip, int(tcpPort), int(udpPort)), nil
}

// URL returns the node URL of n. See ParseURL for the format.
func (n *Node) URL() string {
	nodeid := fmt.Sprintf("%x", n.id[:])
	u := url.URL{Scheme: "qnode"}
	if n.Incomplete() {
		u.Host = nodeid
	} else {
		addr := net.TCPAddr{IP: n.IP(), Port: n.TCP()}
		u.User = url.User(nodeid)
		u.Host = addr.String()
		if n.UDP() != n.TCP() {
			u.RawQuery = "discport=" + strconv.Itoa(n.UDP())
		}
	}
	return u.String()
}
