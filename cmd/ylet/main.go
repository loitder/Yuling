// Command ylet launches the Yuling Go compute node agent daemon.
package main

import (
	"github.com/loitder/yuling/cmd/ylet/app"
)

func main() {
	app.NewApp().Run()
}
