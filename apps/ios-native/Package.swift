// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "BcGame",
    platforms: [
        .iOS(.v17),
        .macOS(.v14)
    ],
    products: [
        .executable(name: "BcGame", targets: ["BcGame"])
    ],
    targets: [
        .executableTarget(
            name: "BcGame",
            resources: [
                .copy("Resources")
            ],
            swiftSettings: [
                .enableUpcomingFeature("StrictConcurrency")
            ]
        ),
        .testTarget(
            name: "BcGameCoreTests",
            dependencies: ["BcGame"],
            swiftSettings: [
                .enableUpcomingFeature("StrictConcurrency")
            ]
        )
    ]
)
