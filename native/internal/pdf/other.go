//go:build !windows || !amd64

package pdf

import "errors"

func launch(root string) (*Document, error) { return nil, errors.New("PDF 预览需要 Windows x64") }
func Worker() int                           { return 1 }
