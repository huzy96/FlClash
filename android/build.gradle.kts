allprojects {
    repositories {
        google()
        mavenCentral()
    }
}

val newBuildDir: Directory =
    rootProject.layout.buildDirectory
        .dir("../../build")
        .get()
rootProject.layout.buildDirectory.value(newBuildDir)

subprojects {
    val newSubprojectBuildDir: Directory = newBuildDir.dir(project.name)
    project.layout.buildDirectory.value(newSubprojectBuildDir)
}

subprojects {
    project.evaluationDependsOn(":app")
}

gradle.projectsEvaluated {
    // flutter_js pins compileSdk 34; keep every module on the shared one so no
    // second SDK platform is downloaded.
    allprojects {
        val android = extensions.findByName("android") ?: return@allprojects
        runCatching {
            android.javaClass
                .getMethod("setCompileSdk", Int::class.javaPrimitiveType)
                .invoke(android, libs.versions.compileSdk.get().toInt())
        }.onFailure { logger.info("No compileSdk to override in ${project.name}") }
    }
    allprojects {
        tasks.withType<JavaCompile>().configureEach {
            sourceCompatibility = JavaVersion.VERSION_17.toString()
            targetCompatibility = JavaVersion.VERSION_17.toString()
        }
        tasks.withType<org.jetbrains.kotlin.gradle.tasks.KotlinCompile>().configureEach {
            compilerOptions {
                jvmTarget.set(org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17)
            }
        }
    }
}

tasks.register<Delete>("clean") {
    delete(rootProject.layout.buildDirectory)
}
