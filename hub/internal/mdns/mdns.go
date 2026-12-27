package mdns

import (
	"fmt"
	"log"

	"github.com/grandcat/zeroconf"
)

const ServiceType = "_lumidock._tcp"

type Advertiser struct {
	server *zeroconf.Server
}

func Start(instanceName string, port int, hubID, scheme, fingerprint string) *Advertiser {
	txt := []string{
		"hubId=" + hubID,
		"scheme=" + scheme,
		"proto=1",
	}
	if fingerprint != "" {
		txt = append(txt, "fp="+fingerprint)
	}
	srv, err := zeroconf.Register(instanceName, ServiceType, "local.", port, txt, nil)
	if err != nil {
		log.Printf("[mdns] warning: failed to advertise %s on port %d: %v", ServiceType, port, err)
		return &Advertiser{}
	}
	log.Printf("[mdns] advertising %s (%s) on port %d", instanceName, ServiceType, port)
	return &Advertiser{server: srv}
}

func (a *Advertiser) Shutdown() {
	if a != nil && a.server != nil {
		a.server.Shutdown()
	}
}

func FormatServiceURL(host string, port int, scheme string) string {
	return fmt.Sprintf("%s://%s:%d", scheme, host, port)
}
