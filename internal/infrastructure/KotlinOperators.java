import com.intellij.openapi.util.Disposer;
import com.intellij.psi.PsiErrorElement;
import com.intellij.psi.util.PsiTreeUtil;
import java.nio.charset.StandardCharsets;
import org.jetbrains.kotlin.cli.jvm.compiler.EnvironmentConfigFiles;
import org.jetbrains.kotlin.cli.jvm.compiler.KotlinCoreEnvironment;
import org.jetbrains.kotlin.compiler.plugin.CompilerPluginRegistrar;
import org.jetbrains.kotlin.config.CompilerConfiguration;
import org.jetbrains.kotlin.psi.KtBinaryExpression;
import org.jetbrains.kotlin.psi.KtPsiFactory;

class KotlinOperators {
    public static void main(String[] args) throws Exception {
        String input = new String(System.in.readAllBytes(), StandardCharsets.UTF_8);
        // PSI expects LF and reports UTF-16 offsets; use the original UTF-8 bytes for edits.
        StringBuilder text = new StringBuilder(input.length());
        int[] offsets = new int[input.length() + 1];
        int total = 0;
        for (int i = 0; i < input.length();) {
            int cp = input.codePointAt(i);
            offsets[text.length()] = total;
            i += Character.charCount(cp);
            total += cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4;
            if (cp == '\r') {
                if (i < input.length() && input.charAt(i) == '\n') {
                    ++i;
                    ++total;
                }
                cp = '\n';
            }
            text.appendCodePoint(cp);
        }
        offsets[text.length()] = total;

        var disposable = Disposer.newDisposable();
        try {
            var configuration = new CompilerConfiguration();
            registerExtensionStorage(configuration);
            var environment = KotlinCoreEnvironment.createForProduction(
                    disposable, configuration, EnvironmentConfigFiles.JVM_CONFIG_FILES);
            var file = new KtPsiFactory(environment.getProject(), false).createFile("Input.kt", text.toString());
            if (PsiTreeUtil.findChildOfType(file, PsiErrorElement.class) != null) {
                throw new IllegalArgumentException("Kotlin source contains syntax errors");
            }
            for (var expression : PsiTreeUtil.findChildrenOfType(file, KtBinaryExpression.class)) {
                var operation = expression.getOperationReference();
                switch (operation.getText()) {
                    case "==", "!=", "<", "<=", ">", ">=" -> {
                        var range = operation.getTextRange();
                        System.out.println(offsets[range.getStartOffset()] + " " + offsets[range.getEndOffset()]);
                    }
                    default -> { }
                }
            }
        } finally {
            Disposer.dispose(disposable);
        }
    }

    private static void registerExtensionStorage(CompilerConfiguration configuration) throws ReflectiveOperationException {
        try {
            Class.forName("org.jetbrains.kotlin.cli.FrontendConfigurationKeysKt")
                    .getMethod("setExtensionsStorage", CompilerConfiguration.class, CompilerPluginRegistrar.ExtensionStorage.class)
                    .invoke(null, configuration, new CompilerPluginRegistrar.ExtensionStorage());
        } catch (ClassNotFoundException | NoSuchMethodException ignored) {
            // Older standalone compilers do not require explicit storage.
        }
    }
}
