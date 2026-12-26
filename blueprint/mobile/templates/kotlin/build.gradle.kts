plugins {
    kotlin("multiplatform") version "2.5.0"
}

repositories { mavenCentral() }

kotlin {
    jvmToolchain(21)
    jvm {
        compilerOptions {
            jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_11)
        }
    }
    iosArm64()
    iosSimulatorArm64()
    macosArm64()

    sourceSets {
        commonMain.dependencies {
            api("org.jetbrains.kotlinx:kotlinx-serialization-json:1.13.0")
            api("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.11.0")
            api("io.ktor:ktor-client-core:3.6.3")
        }
        jvmMain.dependencies { implementation("io.ktor:ktor-client-okhttp:3.6.3") }
        appleMain.dependencies { implementation("io.ktor:ktor-client-darwin:3.6.3") }
        commonTest.dependencies { implementation(kotlin("test")) }
    }
}
