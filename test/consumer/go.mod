// This module is no part of the library: its path is that of somebody else, so
// the compiler refuses internal packages here, as it does for every user. The
// library's own test modules cannot show that the public ones are enough.
module example.com/consumer

go 1.26.0

replace github.com/dernate/gopcxmlda-server => ../..

require github.com/dernate/gopcxmlda-server v0.0.0-00010101000000-000000000000
