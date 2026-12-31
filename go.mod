module github.com/michaelsogos/primebrick-v3-dal-go/v3

go 1.27.5

require github.com/michaelsogos/primebrick-v3-core-go/v3 v3.0.0

require github.com/michaelsogos/primebrick-decimal-go/v3 v3.0.1 // indirect

// measurement against lane state during wave development — the honest
// rs-shaped path edge inside the fabric workspace (mirrors dal-rs path deps);
// release-time the replace dies and the pin is the published artifact.
replace github.com/michaelsogos/primebrick-v3-core-go/v3 => ../primebrick-v3-core-go

replace github.com/michaelsogos/primebrick-decimal-go/v3 => ../primebrick-decimal-go
