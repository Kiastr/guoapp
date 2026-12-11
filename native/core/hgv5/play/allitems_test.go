package lvguoplay

import (
	"reflect"
	"testing"
)

// TestParseAllItemsIDs 覆盖 all_items 目录接口解析：
// 正常提取 item_data_list[].item_id、跳过 v1_ 等无效 ID、错误码与空列表报错。
// 对应用例来源：tsukiyo-zero/hongguotv 2026-11-27 详情页退化修复。
func TestParseAllItemsIDs(t *testing.T) {
	t.Run("提取纯数字分集并保持顺序", func(t *testing.T) {
		body := []byte(`{"code":0,"data":{"item_data_list":[
			{"item_id":"7712033193213299736","title":"第1集"},
			{"item_id":"7712033192923892760","title":"第2集"},
			{"item_id":"7712033192877771800","title":"第3集"}
		]}}`)
		got, err := parseAllItemsIDs(body)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"7712033193213299736", "7712033192923892760", "7712033192877771800"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("跳过 v1_ 前缀等无效ID", func(t *testing.T) {
		body := []byte(`{"code":0,"data":{"item_data_list":[
			{"item_id":"v1_abc123"},
			{"item_id":"7712033193213299736"},
			{"item_id":""},
			{"item_id":"v1_-XYZ"}
		]}}`)
		got, err := parseAllItemsIDs(body)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"7712033193213299736"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("错误码报错", func(t *testing.T) {
		body := []byte(`{"code":-1,"message":"fail"}`)
		if _, err := parseAllItemsIDs(body); err == nil {
			t.Fatal("期望错误码报错")
		}
	})

	t.Run("空分集报错", func(t *testing.T) {
		body := []byte(`{"code":0,"data":{"item_data_list":[]}}`)
		if _, err := parseAllItemsIDs(body); err == nil {
			t.Fatal("期望空分集报错")
		}
	})

	t.Run("格式异常报错", func(t *testing.T) {
		if _, err := parseAllItemsIDs([]byte(`not json`)); err == nil {
			t.Fatal("期望格式异常报错")
		}
	})
}
