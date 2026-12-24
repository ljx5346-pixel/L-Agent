package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAllSliceListsIncludesArchived(t *testing.T) {
	ws := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	table := "| 编号 | 切片描述 |\n|---|---|\n| S01 | 做点事 |\n"
	write("Document/开发文档/切片清单-甲.md", "**切片清单编号：** T1\n"+table)
	write("Document/开发文档/切片清单-乙.md", "**切片清单编号：** T1\n"+table)
	write("Document/归档/202601010000-旧/切片清单-旧.md", "**切片清单编号：** T0\n"+table+"\n| 编号 | 详情文件 |\n|---|---|\n| S01 | 切片清单-旧-委派详情/S01.md |\n")
	write("Document/归档/202601010000-旧/切片清单-旧-委派详情/S01.md", "详情正文")

	docs, err := loadAllSliceLists(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 3 || !docs[0].archived || docs[1].archived || docs[2].archived {
		t.Fatalf("unexpected docs: %+v", docs)
	}
}
