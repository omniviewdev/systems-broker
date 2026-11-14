//go:build linux || windows

package services

import v1 "github.com/omniviewdev/systems-broker/api/v1"

func serviceRecord(service *v1.Service) *v1.Record {
	return &v1.Record{Id: service.GetName(), Value: &v1.Record_Service{Service: service}}
}
