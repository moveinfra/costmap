package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/model"
)

// GET /api/compare answers with the comparison of the AWS resources with the EU clouds, in the currency asked for;
// GET /api/resource carries the row of its resource. Both are answered by the in-process Get of the static demo
// byte for byte as over HTTP, and nothing but the store is read.
func TestCompareRoute(t *testing.T) {
	e := newEnv(t).login()
	id := e.addAccount(map[string]string{"provider": "aws", "name": "prod", "aws_profile": "sandbox"})
	scan := testScan(id, "prod", "aws")
	scan.AccountID = id
	if err := e.store.SaveScan(scan); err != nil {
		t.Fatal(err)
	}
	var c eucompare.Comparison
	a := e.do("GET", "/api/compare?currency=EUR", nil)
	if a.status != http.StatusOK {
		t.Fatalf("GET /api/compare: %d %s", a.status, a.body)
	}
	a.json(t, &c)
	if c.Currency != "EUR" || c.Resources != 1 || c.Compared != 1 || c.NotPriced != 1 || !c.AtLeast || len(c.Providers) != 5 || c.Index.Date == "" {
		t.Errorf("comparison: %+v", c)
	}
	if c.Call.URL != eucompare.CallURL {
		t.Errorf("call %q", c.Call.URL)
	}
	if a := e.do("GET", "/api/compare?currency=GBP", nil); a.status != http.StatusBadRequest {
		t.Errorf("GBP: %d", a.status)
	}
	var d struct {
		Currency  string         `json:"currency"`
		EUCompare *eucompare.Row `json:"eu_compare"`
	}
	res := scan.Resources[0].ID
	e.do("GET", "/api/resource?id="+res+"&currency=USD", nil).json(t, &d)
	if d.EUCompare == nil || d.EUCompare.Compared == nil || d.EUCompare.Compared.Currency != "USD" || len(d.EUCompare.Cells) != 5 {
		t.Errorf("resource: %+v", d.EUCompare)
	}
	for _, path := range []string{"/api/compare?currency=native", "/api/resource?id=" + res + "&currency=EUR"} {
		over := e.do("GET", path, nil)
		status, body, err := e.srv.Get(context.Background(), path)
		if err != nil || status != over.status || string(body) != over.body {
			t.Errorf("GET %s: in process %d %v, over HTTP %d", path, status, err, over.status)
		}
	}
}

// An UpCloud resource carries eu_others (the other EU clouds) and no eu_compare; an AWS resource the other way round.
func TestResourceOtherEUClouds(t *testing.T) {
	e := newEnv(t).login()
	id := e.addAccount(map[string]string{"provider": "aws", "name": "prod", "aws_profile": "sandbox"})
	scan := testScan(id, "prod", "aws")
	scan.AccountID = id
	scan.Resources = append(scan.Resources, model.Resource{ID: "up-1", Provider: "upcloud", Kind: "upcloud.server", KindLabel: "Servers", Name: "up", Type: "2xCPU-4GB",
		Lines: []model.CostLine{{Component: "Server plan", Quantity: 1, Unit: "server", Amount: model.FromFloat(30.8), Currency: "USD", Basis: model.BasisList}}})
	if err := e.store.SaveScan(scan); err != nil {
		t.Fatal(err)
	}
	var d struct {
		EUCompare *eucompare.Row    `json:"eu_compare"`
		EUOthers  *eucompare.Others `json:"eu_others"`
	}
	e.do("GET", "/api/resource?id=up-1&currency=EUR", nil).json(t, &d)
	if d.EUCompare != nil || d.EUOthers == nil || len(d.EUOthers.Cells) != 4 {
		t.Errorf("UpCloud: %+v %+v", d.EUCompare, d.EUOthers)
	}
	d.EUCompare, d.EUOthers = nil, nil
	e.do("GET", "/api/resource?id="+scan.Resources[0].ID+"&currency=EUR", nil).json(t, &d)
	if d.EUCompare == nil || d.EUOthers != nil {
		t.Errorf("AWS: %+v %+v", d.EUCompare, d.EUOthers)
	}
}
