// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "ForestClient",
    platforms: [.iOS(.v15), .macOS(.v12), .tvOS(.v15), .watchOS(.v8)],
    products: [.library(name: "ForestClient", targets: ["ForestClient"])],
    targets: [.target(name: "ForestClient")]
)
