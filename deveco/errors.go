package main

import "errors"

var (
	// errNoStreamID 表示调用方没有拿到宿主流 id。
	errNoStreamID = errors.New("no stream id")
	// errHostReturnedNotOK 表示宿主回包不是成功态。
	errHostReturnedNotOK = errors.New("host returned not-ok")
)
