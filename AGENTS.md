# Go 单元测试约束

- UT 统一使用 GoConvey 和 Mockey。
- 一个生产代码文件对应一个 `*_test.go` 文件。
- 每个被测函数尽量由一个顶层 `Test*` 函数覆盖，不同场景使用嵌套的 `Convey` 或 `PatchConvey`。
- 运行 Mockey 测试时必须关闭内联，使用以下命令：

  ```sh
  go test -gcflags="all=-l -N" ./...
  ```
