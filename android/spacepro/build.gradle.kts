plugins {
    id("persona.android.application")
    id("persona.spatial.compose")
    id("org.jetbrains.kotlin.plugin.serialization")
    alias(libs.plugins.ksp)
}

val spaceProAppId = providers.gradleProperty("personaSpaceProApplicationId")
    .getOrElse("com.example.persona.spacepro")
val spaceProAppLabel = providers.gradleProperty("personaSpaceProAppLabel")
    .getOrElse("Persona")
val spaceProVersionCode = providers.gradleProperty("personaSpaceProVersionCode")
    .map(String::toInt)
    .getOrElse(1)
val spaceProVersionName = providers.gradleProperty("personaSpaceProVersionName")
    .getOrElse("V1.0.0")

android {
    namespace = "persona.spacepro"
    // App Functions (androidx.appfunctions) needs the API 37 platform; minSdk and targetSdk stay 35
    // so PICO OS behaviour changes are not opted in.
    compileSdk = 37

    defaultConfig {
        applicationId = spaceProAppId
        minSdk = 35
        targetSdk = 35
        versionCode = spaceProVersionCode
        versionName = spaceProVersionName

        manifestPlaceholders["spaceproAppLabel"] = spaceProAppLabel
        ndk {
            abiFilters += "arm64-v8a"
        }
        androidResources {
            noCompress += listOf(".bundle", ".glb", ".ktx", ".usdz")
        }
        vectorDrawables {
            useSupportLibrary = true
        }
    }

    testOptions.unitTests.isIncludeAndroidResources = true

    buildTypes {
        debug {
            isMinifyEnabled = false
        }
        release {
            isMinifyEnabled = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    buildFeatures {
        compose = true
        buildConfig = true
    }

    packaging {
        jniLibs {
            // Uncompressed aligned .so storage preserves 16 KB (0x4000) ELF page alignment on Android 15/16.
            useLegacyPackaging = false
        }
        resources {
            excludes += setOf(
                "META-INF/LICENSE*",
                "META-INF/NOTICE*",
                "META-INF/AL2.0",
                "META-INF/LGPL2.1",
                "META-INF/versions/9/OSGI-INF/MANIFEST.MF",
            )
        }
    }
}

dependencies {
    implementation(project(":core:contracts"))
    implementation(project(":core:domain"))
    implementation(project(":core:hub"))
    implementation(project(":core:demo"))
    implementation(project(":core:terminal"))

    implementation(libs.androidx.core)
    implementation(libs.androidx.annotation)
    implementation(libs.androidx.appcompat)
    implementation(libs.androidx.lifecycle.spatial)
    implementation(libs.coroutines.android)
    implementation(libs.serialization.json)
    implementation(libs.okhttp)
    implementation(libs.zxing)
    implementation(libs.androidx.appfunctions)
    ksp(libs.androidx.appfunctions.compiler)

    implementation(platform(libs.pico.spatial.bom))
    implementation(libs.pico.spatial.core)
    implementation(libs.pico.spatial.foundation)
    implementation(libs.pico.spatial.ui.platform)
    implementation(libs.pico.spatial.ui.foundation)
    implementation(libs.pico.spatial.ui.design)

    testImplementation(libs.junit)
    testImplementation("org.robolectric:robolectric:${libs.versions.robolectric.get()}")
    // Match the Compose runtime provided by the PICO Spatial BOM.
    testImplementation("androidx.compose.ui:ui-test-junit4:1.10.4")
    testImplementation(libs.coroutines.test)
}

// Required by PICO Spatial BOM 6.3.4 so upstream Jetpack Compose UI artifacts do not collide with Spatial UI.
configurations.all {
    resolutionStrategy {
        exclude("androidx.compose.ui", "ui")
        exclude("androidx.compose.ui", "ui-graphics")
        exclude("androidx.compose.ui", "ui-text")
        exclude("androidx.compose.foundation", "foundation")
    }
}
