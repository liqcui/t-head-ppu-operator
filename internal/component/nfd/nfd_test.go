package nfd

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/liqcui/t-head-gpu-operator/api/v1alpha1"
)

func TestRenderDetectionRule(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{}
	objs, err := New(nil, "thead-operator").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 1 {
		t.Fatalf("objs = %d, want 1 NodeFeatureRule", len(objs))
	}
	u := objs[0].(*unstructured.Unstructured)
	if u.GetKind() != "NodeFeatureRule" || u.GetName() != "ppu-detection" {
		t.Fatalf("unexpected object %s/%s", u.GetKind(), u.GetName())
	}
	rules, ok, err := unstructured.NestedSlice(u.Object, "spec", "rules")
	if err != nil || !ok || len(rules) != 1 {
		t.Fatalf("rules = %v, ok=%v, err=%v", rules, ok, err)
	}
	rule := rules[0].(map[string]interface{})
	labels := rule["labels"].(map[string]interface{})
	if labels["ppu.alibabacloud.com/device"] != "true" {
		t.Errorf("labels = %v", labels)
	}
	matches := rule["matchFeatures"].([]interface{})
	exprs := matches[0].(map[string]interface{})["matchExpressions"].(map[string]interface{})
	class := exprs["class"].(map[string]interface{})["value"].([]interface{})
	if len(class) != 2 || class[0] != "0302" {
		t.Errorf("class whitelist = %v, want [0302 030200]", class)
	}
}

func TestReuseExistingSkipsRule(t *testing.T) {
	p := &v1alpha1.PPUClusterPolicy{}
	p.Spec.NodeFeature.ReuseExisting = true
	objs, err := New(nil, "thead-operator").Render(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 0 {
		t.Fatalf("objs = %d, want 0 when reusing the existing rule", len(objs))
	}
}
