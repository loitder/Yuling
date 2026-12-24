// Command yl-master runs the Yuling Go control plane and northbound HTTP/MCP gateway.
package main

import (
	"github.com/loitder/yuling/cmd/yl-master/app"
)

func main() {
	app.NewApp().Run()
}
