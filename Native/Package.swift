// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "FootbridgeNative",
    platforms: [.macOS(.v14)],
    products: [
        .executable(name: "FootbridgeApp", targets: ["FootbridgeApp"]),
        .executable(name: "footbridge-native-bridge", targets: ["FootbridgeNativeBridge"]),
    ],
    targets: [
        .executableTarget(name: "FootbridgeApp", dependencies: ["FootbridgeNative"]),
        .target(
            name: "FootbridgeNative",
            linkerSettings: [.linkedLibrary("sqlite3")]
        ),
        .executableTarget(
            name: "FootbridgeNativeBridge",
            dependencies: ["FootbridgeNative"]
        ),
        .testTarget(
            name: "FootbridgeNativeTests",
            dependencies: ["FootbridgeNative"]
        ),
        .testTarget(name: "FootbridgeAppTests", dependencies: ["FootbridgeApp"]),
    ]
)
